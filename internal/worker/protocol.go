package worker

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"sync"
)

// IPCMajor/IPCMinor — точная версия framing/полей; совместимость требует
// совпадения обоих. MaxHeaderBytes ограничивает JSON metadata 64 КиБ,
// wireHeaderBytes=20 задаёт prefix magic/version/длины/CRC32C, не payload.
const (
	IPCMajor = 1
	// IPCMinor=5 добавляет потоковую выдачу имён captures для regexp замены.
	// Точное совпадение исключает worker без нового протокола.
	IPCMinor        = 5
	MaxHeaderBytes  = 64 << 10
	wireHeaderBytes = 20
)

var (
	// ErrProtocol — недопустимый кадр IPC.
	ErrProtocol = errors.New("недопустимый кадр IPC")
	// ErrProtocolVersion — несовместимая версия IPC.
	ErrProtocolVersion = errors.New("несовместимая версия IPC")
	// ErrFrameSize — недопустимый размер кадра IPC.
	ErrFrameSize = errors.New("недопустимый размер кадра IPC")
	// ErrStaleReply — устаревший ответ worker.
	ErrStaleReply = errors.New("устаревший ответ worker")
	// ErrLateReply — ответ операции после отмены или завершения.
	ErrLateReply = errors.New("ответ операции после отмены или завершения")
)

// MessageKind — закрытый enum transport/request/permit/terminal сообщений IPC.
// Обычные ответы проверяются ReplyTracker, Hello имеет отдельные нулевые bindings.
type MessageKind string

// HelloMessage согласует процесс; AcceptedMessage подтверждает приём запроса;
// StartMessage/ReadViewportMessage запрашивают работу. ViewportMessage,
// ProgressMessage и CommitBatchMessage передают ограниченные результаты;
// CancelMessage запрашивает остановку. BeginIOMessage/PermitIOMessage/EndIOMessage
// ограничивают один syscall, BeginComputeMessage/PermitComputeMessage/
// EndComputeMessage — одно непрерываемое вычисление. CompletedMessage,
// IncompleteMessage, FailedMessage завершают запрос полным/неполным/ошибочным исходом.
const (
	HelloMessage         MessageKind = "Hello"
	AcceptedMessage      MessageKind = "Accepted"
	StartMessage         MessageKind = "Start"
	ReadViewportMessage  MessageKind = "ReadViewport"
	ViewportMessage      MessageKind = "Viewport"
	ProgressMessage      MessageKind = "Progress"
	CommitBatchMessage   MessageKind = "CommitBatch"
	CancelMessage        MessageKind = "Cancel"
	BeginIOMessage       MessageKind = "BeginIO"
	PermitIOMessage      MessageKind = "PermitIO"
	EndIOMessage         MessageKind = "EndIO"
	BeginComputeMessage  MessageKind = "BeginCompute"
	PermitComputeMessage MessageKind = "PermitCompute"
	EndComputeMessage    MessageKind = "EndCompute"
	CompletedMessage     MessageKind = "Completed"
	IncompleteMessage    MessageKind = "Incomplete"
	FailedMessage        MessageKind = "Failed"
)

// valid проверяет закрытый набор kinds IPC до разбора переходов конкретного запроса.
func (k MessageKind) valid() bool {
	switch k {
	case HelloMessage, AcceptedMessage, StartMessage, ReadViewportMessage, ViewportMessage, ProgressMessage, CommitBatchMessage, CancelMessage, BeginIOMessage, PermitIOMessage, EndIOMessage, BeginComputeMessage, PermitComputeMessage, EndComputeMessage, CompletedMessage, IncompleteMessage, FailedMessage:
		return true
	}
	return false
}

// validIOKind допускает лишь перечисленные файловые/системные шаги parent gate.
func validIOKind(kind string) bool {
	switch kind {
	case "Open", "Stat", "Enumerate", "Permissions", "ReadAt", "WriteAt", "Shrink", "Sync", "Close", "Rename", "Link", "Unlink", "ReplaceFile", "Space", "Mkdir", "SystemInfo":
		return true
	}
	return false
}

// validWorkerCode проверяет безопасный код отказа без текста error/path/query.
func validWorkerCode(code string) bool {
	switch code {
	case "NoSpace", "AccessDenied", "NotFound", "UnsafeSource", "InvalidEncoding":
		return true
	}
	switch code {
	case "", "InvalidRequest", "Cancelled", "IOFailure", "StaleSource", "ProtocolFailure", "TimeLimit", "InternalFailure", "NoMemory", "Incomplete", "RecoveryRequired":
		return true
	}
	return false
}

// validRole ограничивает worker роли Bulk, Viewport и State.
func validRole(role Role) bool { return role == BulkRole || role == ViewportRole || role == StateRole }

// Header содержит только bindings/счётчики/код команды, не текст документа.
// Kind/Role выбирают enum пути; OperationID/RequestID связывают запрос,
// DocumentID/ExpectedRevision/RootID/WindowGeneration — снимок и проекцию.
// StepID/IOKind/IOBytes/Handle описывают отдельный разрешаемый шаг;
// Publishing — право публикации, Published — факт эффекта, Durable — факт Sync.
// Code — allowlist отказа, ProcessedBytes/ProcessedLines/TotalBytes/TotalKnown —
// прогресс с единицами bytes/строки и явной неизвестностью общего объёма.
// Command разбирает Handler; Offset/ReadBytes/EOF относятся к порции чтения.
// RegexpBudgetNanos — parent budget одного вызова, ноль оставляет policy.
// Header.Validate не заменяет fences последовательности и проверки payload.
type Header struct {
	Durable          bool        `json:"durable,omitempty"`
	Kind             MessageKind `json:"kind"`
	OperationID      uint64      `json:"operationID,omitempty"`
	RequestID        uint64      `json:"requestID,omitempty"`
	DocumentID       uint64      `json:"documentID,omitempty"`
	ExpectedRevision uint64      `json:"expectedRevision,omitempty"`
	RootID           uint64      `json:"rootID,omitempty"`
	WindowGeneration uint64      `json:"windowGeneration,omitempty"`
	StepID           uint64      `json:"stepID,omitempty"`
	Role             Role        `json:"role"`
	IOKind           string      `json:"ioKind,omitempty"`
	IOBytes          uint32      `json:"ioBytes,omitempty"`
	Handle           uint64      `json:"handle,omitempty"`
	Publishing       bool        `json:"publishing,omitempty"`
	Published        bool        `json:"published,omitempty"`
	Code             string      `json:"code,omitempty"`
	ProcessedBytes   uint64      `json:"processedBytes,omitempty"`
	ProcessedLines   uint64      `json:"processedLines,omitempty"`
	TotalBytes       uint64      `json:"totalBytes,omitempty"`
	TotalKnown       bool        `json:"totalKnown,omitempty"`
	Command          string      `json:"command,omitempty"`
	// RegexpBudgetNanos задаётся parent для одного вызова; ноль использует policy.
	RegexpBudgetNanos int64  `json:"regexpBudgetNanos,omitempty"`
	Offset            uint64 `json:"offset,omitempty"`
	ReadBytes         uint32 `json:"readBytes,omitempty"`
	EOF               bool   `json:"eof,omitempty"`
}

// Validate проверяет h: enums, ненулевые operation/request вне Hello,
// обязательные document/root/revision/window для viewport, StepID/IOKind
// для permits, counts/порции≤256 КиБ и неотрицательный regexp budget.
// Возвращает ErrProtocol при нарушении, иначе nil; последовательность, payload
// и права Command проверяют ReplyTracker/Handler, а не только этот метод.
func (h Header) Validate() error {
	if h.RegexpBudgetNanos < 0 {
		return ErrProtocol
	}
	if !h.Kind.valid() || !validRole(h.Role) || !validWorkerCode(h.Code) || h.IOBytes > MaxPayloadBytes || h.ReadBytes > MaxPayloadBytes || !h.TotalKnown && h.TotalBytes != 0 || h.TotalKnown && h.ProcessedBytes > h.TotalBytes {
		return ErrProtocol
	}
	if h.Kind == HelloMessage {
		if h.OperationID != 0 || h.RequestID != 0 || h.StepID != 0 {
			return ErrProtocol
		}
		return nil
	}
	if h.OperationID == 0 || h.RequestID == 0 {
		return ErrProtocol
	}
	if (h.Kind == ReadViewportMessage || h.Kind == ViewportMessage) && (h.DocumentID == 0 || h.RootID == 0 || h.ExpectedRevision == 0 || h.WindowGeneration == 0) {
		return ErrProtocol
	}
	switch h.Kind {
	case BeginIOMessage, PermitIOMessage, EndIOMessage:
		if h.StepID == 0 || !validIOKind(h.IOKind) {
			return ErrProtocol
		}
	case BeginComputeMessage, PermitComputeMessage, EndComputeMessage:
		if h.StepID == 0 || h.IOKind != "Regexp" {
			return ErrProtocol
		}
	}
	return nil
}

// Frame связывает checked Header с owned bounded Payload. ReadFrame выдаёт
// отдельный slice; WriteFrame заимствует его до возврата. Supervisor при принятии
// асинхронного запроса копирует payload, его размер не определяет размер документа.
type Frame struct {
	Header  Header
	Payload []byte
}

// crcTable задаёт CRC32C Castagnoli для prefix/header/payload текущего framing.
var crcTable = crc32.MakeTable(crc32.Castagnoli)

// WriteFrame принимает обязательный writer и frame с checked Header и
// заимствованным Payload≤256 КиБ. Пишет UEIP prefix, JSON header≤64 КиБ и payload
// с CRC32C. Возвращает ошибку протокола/размера/writer либо io.ErrShortWrite;
// частичный кадр не повторяется вслепую. Владение writer/payload не забирает,
// успех не подтверждает, что worker принял или исполнил команду.
func WriteFrame(writer io.Writer, frame Frame) error {
	if writer == nil {
		return ErrProtocol
	}
	if err := frame.Header.Validate(); err != nil {
		return err
	}
	if len(frame.Payload) > MaxPayloadBytes {
		return ErrFrameSize
	}
	header, err := json.Marshal(frame.Header)
	if err != nil {
		return ErrProtocol
	}
	if len(header) > MaxHeaderBytes {
		return ErrFrameSize
	}
	var prefix [wireHeaderBytes]byte
	copy(prefix[:4], "UEIP")
	binary.LittleEndian.PutUint16(prefix[4:6], IPCMajor)
	binary.LittleEndian.PutUint16(prefix[6:8], IPCMinor)
	binary.LittleEndian.PutUint32(prefix[8:12], uint32(len(header)))
	binary.LittleEndian.PutUint32(prefix[12:16], uint32(len(frame.Payload)))
	crc := crc32.Update(0, crcTable, prefix[:16])
	crc = crc32.Update(crc, crcTable, header)
	crc = crc32.Update(crc, crcTable, frame.Payload)
	binary.LittleEndian.PutUint32(prefix[16:], crc)
	for _, data := range [][]byte{prefix[:], header, frame.Payload} {
		if len(data) == 0 {
			continue
		}
		n, err := writer.Write(data)
		if err != nil {
			return err
		}
		if n != len(data) {
			return io.ErrShortWrite
		}
	}
	return nil
}

// strictHeader запрещает дубли/неизвестные ключи и хвост JSON до Header.Validate.
func strictHeader(data []byte) (Header, error) {
	var header Header
	tokens := json.NewDecoder(bytes.NewReader(data))
	start, err := tokens.Token()
	if err != nil || start != json.Delim('{') {
		return header, ErrProtocol
	}
	seen := make(map[string]bool)
	for tokens.More() {
		token, err := tokens.Token()
		if err != nil {
			return header, ErrProtocol
		}
		key, ok := token.(string)
		if !ok || seen[key] || !validHeaderKey(key) {
			return header, ErrProtocol
		}
		seen[key] = true
		var value json.RawMessage
		if err = tokens.Decode(&value); err != nil {
			return header, ErrProtocol
		}
	}
	end, err := tokens.Token()
	if err != nil || end != json.Delim('}') {
		return header, ErrProtocol
	}
	if _, err = tokens.Token(); err != io.EOF {
		return header, ErrProtocol
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err = decoder.Decode(&header); err != nil {
		return header, ErrProtocol
	}
	return header, header.Validate()
}

// validHeaderKey перечисляет поля ровно текущей схемы JSON header, без расширений по умолчанию.
func validHeaderKey(key string) bool {
	if key == "durable" || key == "regexpBudgetNanos" {
		return true
	}
	switch key {
	case "kind", "operationID", "requestID", "documentID", "expectedRevision", "rootID", "windowGeneration", "stepID", "role", "ioKind", "ioBytes", "handle", "publishing", "published", "code", "processedBytes", "processedLines", "totalBytes", "totalKnown", "command", "offset", "readBytes", "eof":
		return true
	}
	return false
}

// ReadFrame принимает обязательный reader и читает ровно один UEIP кадр.
// До аллокаций проверяет magic/точные IPCMajor/IPCMinor и bounded длины;
// проверяет строгий JSON Header и CRC32C. Возвращает owned Frame либо ошибку
// протокола/версии/размера/чтения. Частичное чтение не выдаётся как полный кадр;
// reader остаётся у caller, семантику последовательности проверяет ReplyTracker.
func ReadFrame(reader io.Reader) (Frame, error) {
	if reader == nil {
		return Frame{}, ErrProtocol
	}
	var prefix [wireHeaderBytes]byte
	if _, err := io.ReadFull(reader, prefix[:]); err != nil {
		return Frame{}, err
	}
	if string(prefix[:4]) != "UEIP" {
		return Frame{}, ErrProtocol
	}
	if binary.LittleEndian.Uint16(prefix[4:6]) != IPCMajor || binary.LittleEndian.Uint16(prefix[6:8]) != IPCMinor {
		return Frame{}, ErrProtocolVersion
	}
	headerBytes := binary.LittleEndian.Uint32(prefix[8:12])
	payloadBytes := binary.LittleEndian.Uint32(prefix[12:16])
	if headerBytes == 0 || headerBytes > MaxHeaderBytes || payloadBytes > MaxPayloadBytes {
		return Frame{}, ErrFrameSize
	}
	header := make([]byte, headerBytes)
	if _, err := io.ReadFull(reader, header); err != nil {
		return Frame{}, err
	}
	decoded, err := strictHeader(header)
	if err != nil {
		return Frame{}, err
	}
	payload := make([]byte, payloadBytes)
	if _, err = io.ReadFull(reader, payload); err != nil {
		return Frame{}, err
	}
	crc := crc32.Update(0, crcTable, prefix[:16])
	crc = crc32.Update(crc, crcTable, header)
	crc = crc32.Update(crc, crcTable, payload)
	if crc != binary.LittleEndian.Uint32(prefix[16:20]) {
		return Frame{}, ErrProtocol
	}
	return Frame{Header: decoded, Payload: payload}, nil
}

// ReplyTracker сериализует через mu ответы одного request. lastStep/active/
// permitted отслеживают возрастающий permit, ioKind/compute — его вид,
// cancelled/terminal запрещают новые шаги. Поля не доказывают физический Wait.
type ReplyTracker struct {
	mu                  sync.Mutex
	request             Header
	lastStep            uint64
	active              bool
	permitted           bool
	cancelled, terminal bool
	ioKind              string
	compute             bool
}

// NewReplyTracker принимает валидный request вида Start/ReadViewport.
// Возвращает новый tracker его bindings либо ErrProtocol. Состояние файлов
// и физический owner не создаются; tracker проверяет лишь последовательность кадров.
func NewReplyTracker(request Header) (*ReplyTracker, error) {
	if request.Validate() != nil || (request.Kind != StartMessage && request.Kind != ReadViewportMessage) {
		return nil, ErrProtocol
	}
	return &ReplyTracker{request: request}, nil
}

// Cancel запрещает новые Begin/permits и обычные ответы текущего запроса.
// Параметров/результата нет; End уже разрешённого шага остаётся допустимым
// для учёта фактической публикации. Физическую отмену выполняет Supervisor.
func (t *ReplyTracker) Cancel() { t.mu.Lock(); defer t.mu.Unlock(); t.cancelled = true }

// Permit принимает step ранее принятого Begin и однократно отмечает выдачу
// parent разрешения. Возвращает ErrLateReply после Cancel/terminal либо
// ErrProtocol при неверном/повторном step, иначе nil. Сам permit в pipe не пишет.
func (t *ReplyTracker) Permit(step uint64) error {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.cancelled || t.terminal {
		return ErrLateReply
	}
	if !t.active || t.permitted || t.lastStep != step {
		return ErrProtocol
	}
	t.permitted = true
	return nil
}

// Accept принимает reply Header, проверяет все request/document/root/revision/
// window/role bindings и переходы Begin→Permit→End, затем terminal.
// Возвращает ErrStaleReply/ErrLateReply/ErrProtocol либо nil после учёта кадра.
// После Cancel допустим лишь End уже выданного permit; новые permits и
// ложное завершение активного I/O запрещены. Payload проверяет его потребитель.
func (t *ReplyTracker) Accept(reply Header) error {
	if err := reply.Validate(); err != nil {
		return err
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	r := t.request
	if reply.RequestID != r.RequestID || reply.OperationID != r.OperationID || reply.DocumentID != r.DocumentID || reply.ExpectedRevision != r.ExpectedRevision || reply.RootID != r.RootID || reply.WindowGeneration != r.WindowGeneration || reply.Role != r.Role {
		return ErrStaleReply
	}
	if t.terminal {
		return ErrLateReply
	}
	if t.cancelled && reply.Kind != EndIOMessage && reply.Kind != EndComputeMessage {
		return ErrLateReply
	}
	switch reply.Kind {
	case BeginIOMessage, BeginComputeMessage:
		if t.cancelled {
			return ErrLateReply
		}
		if t.active || reply.StepID <= t.lastStep {
			return ErrProtocol
		}
		t.lastStep = reply.StepID
		t.active = true
		t.permitted = false
		t.ioKind = reply.IOKind
		t.compute = reply.Kind == BeginComputeMessage
	case EndIOMessage, EndComputeMessage:
		if !t.active || !t.permitted || reply.StepID != t.lastStep || reply.IOKind != t.ioKind || (reply.Kind == EndComputeMessage) != t.compute {
			return ErrProtocol
		}
		t.active = false
		t.permitted = false
	case CompletedMessage, IncompleteMessage, FailedMessage:
		if t.active {
			return ErrProtocol
		}
		t.terminal = true
	case AcceptedMessage, ProgressMessage, ViewportMessage, CommitBatchMessage:
		if reply.StepID != 0 {
			return ErrProtocol
		}
	default:
		return ErrProtocol
	}
	return nil
}
