// Package qt ограничивает unsafe/C ABI адаптером; QWidget pointers здесь нет.
package qt

/*
#cgo pkg-config: uniedit-ui
#include "bridge.h"
*/
import "C"

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"unicode/utf8"
	"unsafe"
)

type Handle uint64
type Status uint32

const (
	OK            Status = C.UE_OK
	Invalid       Status = C.UE_INVALID
	ABIMismatch   Status = C.UE_ABI_MISMATCH
	WrongThread   Status = C.UE_WRONG_THREAD
	StaleHandle   Status = C.UE_STALE_HANDLE
	StaleRevision Status = C.UE_STALE_REVISION
	Busy          Status = C.UE_BUSY
	Resource      Status = C.UE_RESOURCE
	Exception     Status = C.UE_EXCEPTION
	Empty         Status = C.UE_EMPTY
)
const (
	MaxPayloadBytes              = C.UE_MAX_PAYLOAD_BYTES
	QueueCapacity                = C.UE_QUEUE_CAPACITY
	BarrierCommand               = C.UE_CMD_BARRIER
	Acknowledged                 = C.UE_EVENT_ACK
	CreateEditorCommand          = C.UE_CMD_CREATE_EDITOR
	BeginProjectionCommand       = C.UE_CMD_BEGIN_PROJECTION
	AppendProjectionCommand      = C.UE_CMD_APPEND_PROJECTION
	FinishProjectionCommand      = C.UE_CMD_FINISH_PROJECTION
	SetSelectionCommand          = C.UE_CMD_SET_SELECTION
	RetainViewCommand            = C.UE_CMD_RETAIN_VIEW
	ReleaseViewCommand           = C.UE_CMD_RELEASE_VIEW
	DisposeViewCommand           = C.UE_CMD_DISPOSE_VIEW
	ShowViewCommand              = C.UE_CMD_SHOW_VIEW
	SetInputCommand              = C.UE_CMD_SET_INPUT
	ResolveEditCommand           = C.UE_CMD_RESOLVE_EDIT
	EditBeginEvent               = C.UE_EVENT_EDIT_BEGIN
	EditDataEvent                = C.UE_EVENT_EDIT_DATA
	EditEndEvent                 = C.UE_EVENT_EDIT_END
	CreateBrowseCommand          = C.UE_CMD_CREATE_BROWSE
	BeginPageCommand             = C.UE_CMD_BEGIN_PAGE
	AppendFragmentCommand        = C.UE_CMD_APPEND_FRAGMENT
	AppendFragmentsCommand       = C.UE_CMD_APPEND_FRAGMENTS
	FinishProjectionStateCommand = C.UE_CMD_FINISH_PROJECTION_STATE
	FinishPageCommand            = C.UE_CMD_FINISH_PAGE
	AcceptEditCommand            = C.UE_CMD_ACCEPT_EDIT
	SetTabStateCommand           = C.UE_CMD_SET_TAB_STATE
	GlobalActionsCommand         = C.UE_CMD_GLOBAL_ACTIONS
	OpenDialogCommand            = C.UE_CMD_OPEN_DIALOG
	NoticeCommand                = C.UE_CMD_NOTICE
	OpenPathDoneCommand          = C.UE_CMD_OPEN_PATH_DONE
	CancelOpenCommand            = C.UE_CMD_CANCEL_OPEN
	PasteCommand                 = C.UE_CMD_PASTE
	ClipboardBeginCommand        = C.UE_CMD_CLIPBOARD_BEGIN
	ClipboardChunkCommand        = C.UE_CMD_CLIPBOARD_CHUNK
	ClipboardCommitCommand       = C.UE_CMD_CLIPBOARD_COMMIT
	ClipboardAbortCommand        = C.UE_CMD_CLIPBOARD_ABORT
	CaptureViewCommand           = C.UE_CMD_CAPTURE_VIEW
	ScrollViewCommand            = C.UE_CMD_SCROLL_VIEW
	EditDataDoneCommand          = C.UE_CMD_EDIT_DATA_DONE
	SwapViewCommand              = C.UE_CMD_SWAP_VIEW
	NavigateLocalCommand         = C.UE_CMD_NAVIGATE_LOCAL
	StylePaletteCommand          = C.UE_CMD_STYLE_PALETTE
	StyleRolesCommand            = C.UE_CMD_STYLE_ROLES
	StyleFoldsCommand            = C.UE_CMD_STYLE_FOLDS
	HighlightAction              = C.UE_ACTION_HIGHLIGHT
	DialogCommand                = C.UE_CMD_DIALOG
	CancelDialogCommand          = C.UE_CMD_CANCEL_DIALOG
	DialogEvent                  = C.UE_EVENT_DIALOG
	CancelAction                 = C.UE_ACTION_CANCEL
	OpenEncodingAction           = C.UE_ACTION_OPEN_ENCODING
	NavigateAction               = C.UE_ACTION_NAVIGATE
	OpenPathEvent                = C.UE_EVENT_OPEN_PATH
	NewAction                    = C.UE_ACTION_NEW
	OpenAction                   = C.UE_ACTION_OPEN
	SaveAsAction                 = C.UE_ACTION_SAVE_AS
	CopyAction                   = C.UE_ACTION_COPY
	CutAction                    = C.UE_ACTION_CUT
	PasteAction                  = C.UE_ACTION_PASTE
	FindAction                   = C.UE_ACTION_FIND
	FindNextAction               = C.UE_ACTION_FIND_NEXT
	ReplaceAction                = C.UE_ACTION_REPLACE
	CloseTabAction               = C.UE_ACTION_CLOSE_TAB

	NextPageAction     = C.UE_ACTION_NEXT_PAGE
	PreviousPageAction = C.UE_ACTION_PREVIOUS_PAGE
	FullProjection     = C.UE_FULL
	WindowedProjection = C.UE_WINDOWED
	ActionEvent        = C.UE_EVENT_ACTION
	SelectAllAction    = C.UE_ACTION_SELECT_ALL
	UndoAction         = C.UE_ACTION_UNDO
	RedoAction         = C.UE_ACTION_REDO
	SaveAction         = C.UE_ACTION_SAVE
	CommandAction      = C.UE_ACTION_COMMAND
	CloseAction        = C.UE_ACTION_CLOSE
)

type Error struct{ Status Status }

func (e *Error) Error() string {
	if e == nil {
		return "ошибка native UI"
	}
	return fmt.Sprintf("ошибка native UI (код %d)", e.Status)
}

// EditFrame не удерживает native память. DecodeEditFrame всегда освобождает
// owned payload, включая malformed/stale ответы, которые вызывающий отбрасывает.
type EditFrame struct {
	Event               Event
	Start, End, GroupID uint64
	Data                []byte
}

// BrowseFragmentPayload содержит только один ограниченный горизонтальный
// фрагмент. OriginalLine==0 означает неизвестный номер; synthetic не нумеруется.
func BrowseFragmentPayload(originalLine, offset, flags uint64, text []byte) ([]byte, error) {
	if len(text) == 0 || len(text) > 64<<10 || flags&^uint64(7) != 0 || flags&4 != 0 && originalLine != 0 || !utf8.Valid(text) {
		return nil, &Error{Status: Invalid}
	}
	for i, b := range text {
		if b == '\n' && i != len(text)-1 || b == '\r' && i != len(text)-1 && !(i == len(text)-2 && text[i+1] == '\n') {
			return nil, &Error{Status: Invalid}
		}
	}
	result := make([]byte, 24+len(text))
	binary.LittleEndian.PutUint64(result, originalLine)
	binary.LittleEndian.PutUint64(result[8:], offset)
	binary.LittleEndian.PutUint64(result[16:], flags)
	copy(result[24:], text)
	return result, nil
}

func DecodeEditFrame(event Event) (EditFrame, error) {
	frame := EditFrame{Event: event}
	frame.Event.Payload = 0
	if event.Payload != 0 {
		data, err := ReadPayload(event.Payload, 0, MaxPayloadBytes)
		freeErr := FreePayload(event.Payload)
		if err != nil {
			return EditFrame{}, err
		}
		if freeErr != nil {
			return EditFrame{}, freeErr
		}
		frame.Data = data
	}
	if event.View == 0 || event.DocumentID == 0 || event.Revision == 0 || event.WindowGeneration == 0 || event.Arg0 == 0 || event.Status > Empty {
		return EditFrame{}, &Error{Status: Invalid}
	}
	switch event.Kind {
	case EditBeginEvent:
		if event.Status != OK || len(frame.Data) != 24 || event.Arg1 < 1 || event.Arg1 > 4 {
			return EditFrame{}, &Error{Status: Invalid}
		}
		frame.Start = binary.LittleEndian.Uint64(frame.Data[:8])
		frame.End = binary.LittleEndian.Uint64(frame.Data[8:16])
		frame.GroupID = binary.LittleEndian.Uint64(frame.Data[16:24])
		frame.Data = nil
		if frame.Start > frame.End || frame.GroupID == 0 {
			return EditFrame{}, &Error{Status: Invalid}
		}
	case EditDataEvent:
		if event.Status != OK || len(frame.Data) == 0 {
			return EditFrame{}, &Error{Status: Invalid}
		}
	case EditEndEvent:
		if len(frame.Data) != 0 {
			return EditFrame{}, &Error{Status: Invalid}
		}
	default:
		return EditFrame{}, &Error{Status: Invalid}
	}
	return frame, nil
}
func statusError(status C.ue_status) error {
	if status == C.UE_OK {
		return nil
	}
	return &Error{Status: Status(status)}
}

type ABIInfo struct{ Major, Minor, RequestBytes, EventBytes, HandleBytes, MaxPayloadBytes, QueueCapacity uint32 }

func QueryABI() (ABIInfo, error) {
	info := C.ue_abi_info{size: C.uint32_t(C.sizeof_ue_abi_info)}
	if err := statusError(C.ue_query_abi(&info)); err != nil {
		return ABIInfo{}, err
	}
	if info.major != C.UE_ABI_MAJOR || info.minor < C.UE_ABI_MINOR || info.request_bytes != C.sizeof_ue_request || info.event_bytes != C.sizeof_ue_event || info.handle_bytes != 8 {
		return ABIInfo{}, &Error{Status: ABIMismatch}
	}
	return ABIInfo{Major: uint32(info.major), Minor: uint32(info.minor), RequestBytes: uint32(info.request_bytes), EventBytes: uint32(info.event_bytes), HandleBytes: uint32(info.handle_bytes), MaxPayloadBytes: uint32(info.max_payload_bytes), QueueCapacity: uint32(info.queue_capacity)}, nil
}

func NewPayload(data []byte) (Handle, error) {
	if len(data) > MaxPayloadBytes {
		return 0, &Error{Status: Invalid}
	}
	var handle C.ue_handle
	status := C.ue_payload_create((*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(data))), C.uint64_t(len(data)), &handle)
	runtime.KeepAlive(data)
	return Handle(handle), statusError(status)
}
func ReadPayload(handle Handle, offset uint64, capacity uint32) ([]byte, error) {
	if capacity > MaxPayloadBytes {
		return nil, &Error{Status: Invalid}
	}
	data := make([]byte, capacity)
	var written C.uint64_t
	status := C.ue_payload_read(C.ue_handle(handle), C.uint64_t(offset), (*C.uint8_t)(unsafe.Pointer(unsafe.SliceData(data))), C.uint64_t(capacity), &written)
	runtime.KeepAlive(data)
	if err := statusError(status); err != nil {
		return nil, err
	}
	if uint64(written) > uint64(len(data)) {
		return nil, &Error{Status: Invalid}
	}
	return data[:uint64(written)], nil
}
func FreePayload(handle Handle) error { return statusError(C.ue_payload_free(C.ue_handle(handle))) }

type Application struct{ handle Handle }

// New/Run/Dispose вызываются на первоначальном runtime.LockOSThread-потоке.
func NewApplication() (*Application, error) {
	var handle C.ue_handle
	if err := statusError(C.ue_app_create(C.UE_ABI_MAJOR, &handle)); err != nil {
		return nil, err
	}
	return &Application{handle: Handle(handle)}, nil
}
func (a *Application) Run() (int32, error) {
	if a == nil {
		return 0, &Error{Status: Invalid}
	}
	var code C.int32_t
	err := statusError(C.ue_app_exec(C.ue_handle(a.handle), &code))
	return int32(code), err
}

func (a *Application) Show() error {
	if a == nil {
		return &Error{Status: Invalid}
	}
	return statusError(C.ue_app_show(C.ue_handle(a.handle)))
}
func (a *Application) Quit() error {
	if a == nil {
		return &Error{Status: Invalid}
	}
	return statusError(C.ue_app_quit(C.ue_handle(a.handle)))
}
func (a *Application) Dispose() error {
	if a == nil {
		return &Error{Status: Invalid}
	}
	return statusError(C.ue_app_dispose(C.ue_handle(a.handle)))
}

type Request struct {
	Kind, Flags                                    uint32
	ID                                             uint64
	View                                           Handle
	DocumentID, ExpectedRevision, WindowGeneration uint64
	Payload                                        Handle
	Arg0, Arg1                                     uint64
}

func (a *Application) Submit(request Request) error {
	if a == nil {
		return &Error{Status: Invalid}
	}
	header := C.ue_request{size: C.uint32_t(C.sizeof_ue_request), major: C.UE_ABI_MAJOR, kind: C.uint32_t(request.Kind), flags: C.uint32_t(request.Flags), request_id: C.uint64_t(request.ID), view_handle: C.uint64_t(request.View), document_id: C.uint64_t(request.DocumentID), expected_revision: C.uint64_t(request.ExpectedRevision), window_generation: C.uint64_t(request.WindowGeneration), payload_handle: C.uint64_t(request.Payload), arg0: C.uint64_t(request.Arg0), arg1: C.uint64_t(request.Arg1)}
	return statusError(C.ue_submit(C.ue_handle(a.handle), &header))
}

type Event struct {
	Kind                                   uint32
	Status                                 Status
	Sequence, RequestID                    uint64
	View                                   Handle
	DocumentID, Revision, WindowGeneration uint64
	Payload                                Handle
	Arg0, Arg1                             uint64
}

func (a *Application) Poll() (Event, bool, error) {
	if a == nil {
		return Event{}, false, &Error{Status: Invalid}
	}
	header := C.ue_event{size: C.uint32_t(C.sizeof_ue_event), major: C.UE_ABI_MAJOR}
	status := C.ue_poll_event(C.ue_handle(a.handle), &header)
	if status == C.UE_EMPTY {
		return Event{}, false, nil
	}
	if err := statusError(status); err != nil {
		return Event{}, false, err
	}
	return Event{Kind: uint32(header.kind), Status: Status(header.status), Sequence: uint64(header.sequence), RequestID: uint64(header.request_id), View: Handle(header.view_handle), DocumentID: uint64(header.document_id), Revision: uint64(header.revision), WindowGeneration: uint64(header.window_generation), Payload: Handle(header.payload_handle), Arg0: uint64(header.arg0), Arg1: uint64(header.arg1)}, true, nil
}
