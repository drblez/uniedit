package worker

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

func validFrame() Frame {
	return Frame{Header: Header{Kind: StartMessage, OperationID: 1, RequestID: 2, ExpectedRevision: 3, RootID: 4, Role: BulkRole}, Payload: []byte("data")}
}

// TestRegexpCallBudgetWire проверяет новое поле strict codec и отказ отрицательного
// бюджета до передачи кадра; прежние кадры с нулём остаются допустимыми.
func TestRegexpCallBudgetWire(t *testing.T) {
	frame := validFrame()
	frame.Header.RegexpBudgetNanos = 123456789
	var buffer bytes.Buffer
	if err := WriteFrame(&buffer, frame); err != nil {
		t.Fatal(err)
	}
	decoded, err := ReadFrame(&buffer)
	if err != nil || decoded.Header != frame.Header {
		t.Fatal(decoded, err)
	}
	frame.Header.RegexpBudgetNanos = -1
	if err = WriteFrame(&buffer, frame); !errors.Is(err, ErrProtocol) {
		t.Fatal(err)
	}
}

func TestProtocolRoundTripAndEveryTruncatedBoundary(t *testing.T) {
	var out bytes.Buffer
	frame := validFrame()
	if err := WriteFrame(&out, frame); err != nil {
		t.Fatal(err)
	}
	wire := append([]byte(nil), out.Bytes()...)
	decoded, err := ReadFrame(bytes.NewReader(wire))
	if err != nil || decoded.Header != frame.Header || !bytes.Equal(decoded.Payload, frame.Payload) {
		t.Fatal(decoded, err)
	}
	for i := 0; i < len(wire); i++ {
		if _, err = ReadFrame(bytes.NewReader(wire[:i])); err == nil {
			t.Fatal("короткий кадр принят", i)
		}
	}
	for _, index := range []int{0, 4, 8, len(wire) - 1} {
		corrupt := append([]byte(nil), wire...)
		corrupt[index] ^= 0xff
		if _, err = ReadFrame(bytes.NewReader(corrupt)); err == nil {
			t.Fatal("повреждение принято", index)
		}
	}
}

type headerOnlyReader struct {
	header    []byte
	extraRead bool
}

func (r *headerOnlyReader) Read(p []byte) (int, error) {
	if len(r.header) == 0 {
		r.extraRead = true
		return 0, io.EOF
	}
	n := copy(p, r.header)
	r.header = r.header[n:]
	return n, nil
}
func TestFrameLengthsRejectedBeforeReadingOrAllocatingBody(t *testing.T) {
	for _, field := range []int{8, 12} {
		var header [20]byte
		copy(header[:4], "UEIP")
		binary.LittleEndian.PutUint16(header[4:6], 1)
		binary.LittleEndian.PutUint16(header[6:8], IPCMinor)
		binary.LittleEndian.PutUint32(header[8:12], 1)
		binary.LittleEndian.PutUint32(header[field:field+4], ^uint32(0))
		reader := &headerOnlyReader{header: header[:]}
		if _, err := ReadFrame(reader); !errors.Is(err, ErrFrameSize) || reader.extraRead {
			t.Fatal("длина проверена после чтения тела", field, err, reader.extraRead)
		}
	}
}

func TestTrackerRejectsStaleRequestsStepsAndLateData(t *testing.T) {
	request := validFrame().Header
	tracker, err := NewReplyTracker(request)
	if err != nil {
		t.Fatal(err)
	}
	frame := Frame{Header: request}
	frame.Header.Kind = BeginIOMessage
	frame.Header.StepID = 1
	frame.Header.IOKind = "ReadAt"
	stale := frame
	stale.Header.RequestID++
	if err = tracker.Accept(stale.Header); !errors.Is(err, ErrStaleReply) {
		t.Fatal(err)
	}
	if err = tracker.Accept(frame.Header); err != nil {
		t.Fatal(err)
	}
	end := frame.Header
	end.Kind = EndIOMessage
	if err = tracker.Accept(end); err == nil {
		t.Fatal("EndIO без permit принят")
	}
	if err = tracker.Permit(1); err != nil {
		t.Fatal(err)
	}
	if err = tracker.Accept(end); err != nil {
		t.Fatal(err)
	}
	if err = tracker.Accept(end); err == nil {
		t.Fatal("EndIO повторён")
	}
	if err = tracker.Accept(frame.Header); err == nil {
		t.Fatal("stepID использован снова")
	}
	tracker.Cancel()
	reply := request
	reply.Kind = CommitBatchMessage
	if err = tracker.Accept(reply); !errors.Is(err, ErrLateReply) {
		t.Fatal("поздние данные применены", err)
	}
}

func TestHeaderRejectsDuplicateAndCaseAliasFields(t *testing.T) {
	for _, data := range []string{`{"kind":"Start","kind":"Start","role":"State","operationID":1,"requestID":1}`, `{"kind":"Start","Kind":"Start","role":"State","operationID":1,"requestID":1}`} {
		if _, err := strictHeader([]byte(data)); err == nil {
			t.Fatal("повтор смыслового поля принят")
		}
	}
}

func FuzzReadFrame(f *testing.F) {
	var out bytes.Buffer
	if err := WriteFrame(&out, validFrame()); err != nil {
		f.Fatal(err)
	}
	f.Add(out.Bytes())
	f.Add([]byte("UEIP"))
	f.Add([]byte{})
	f.Fuzz(func(t *testing.T, input []byte) {
		frame, err := ReadFrame(bytes.NewReader(input))
		if err == nil {
			var wire bytes.Buffer
			if err = WriteFrame(&wire, frame); err != nil {
				t.Fatal("прочитан непригодный кадр", err)
			}
		}
	})
}
