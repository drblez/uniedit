package app

import (
	"context"
	"errors"
	"io"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/scripting"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// scriptEdit удерживает один immutable диапазон, producer и неопубликованный draft.
// Структурные запросы планируются после полного успеха VM, не смешиваются с I/O.
type scriptEdit struct {
	editor      *Editor
	expected    document.Revision
	group       uint64
	span        document.DocRange
	stream      view.CopyStream
	beforeWrite func(context.Context, document.DocRange) error
	prepared    *PreparedEdit
	input       *io.PipeReader
	cancel      context.CancelFunc
	done        chan error
	request     *scripting.Request
	used        bool
}

// newScriptEdit фиксирует логическое выделение или весь root без чтения текста.
func newScriptEdit(ctx context.Context, e *Editor, expected document.Revision, group uint64) (*scriptEdit, error) {
	if ctx == nil || e == nil || group == 0 || e.Document.Snapshot().Revision != expected {
		return nil, document.ErrStale
	}
	span, err := e.WholeRange(ctx)
	if err != nil {
		return nil, err
	}
	if state := e.View.Snapshot(); state.Selection.Active {
		span = state.Selection.Range
	}
	s := &scriptEdit{editor: e, expected: expected, group: group, span: span}
	s.stream = func(ctx context.Context, emit func([]byte) error) error { return e.StreamUTF8(ctx, span, emit) }
	return s, nil
}

// openInput запускает единственный pipe producer; closed input всегда дожидаются.
func (s *scriptEdit) openInput(ctx context.Context) error {
	if s.input != nil {
		return nil
	}
	if s.stream == nil {
		return scripting.ErrAPI
	}
	read, write := io.Pipe()
	run, cancel := context.WithCancel(ctx)
	s.input, s.cancel, s.done = read, cancel, make(chan error, 1)
	go func() {
		err := Guard(s.group, Format, func() error {
			return s.stream(run, func(data []byte) error { _, err := write.Write(data); return err })
		})
		_ = write.CloseWithError(err)
		s.done <- err
	}()
	return nil
}

// closeInput прерывает непрочитанный хвост и дожидается producer перед Commit.
func (s *scriptEdit) closeInput() {
	if s.input == nil {
		return
	}
	s.cancel()
	_ = s.input.Close()
	<-s.done
	s.input = nil
	s.done = nil
}

// begin допускает запись и создаёт ровно одну Undo-группу перед первым write.
func (s *scriptEdit) begin(ctx context.Context) error {
	if s.prepared != nil {
		return nil
	}
	if s.editor == nil {
		return document.ErrReadOnly
	}
	if s.beforeWrite != nil {
		if err := s.beforeWrite(ctx, s.span); err != nil {
			return err
		}
	}
	p, err := s.editor.BeginEdit(ctx, s.expected, s.span, s.group)
	if err != nil {
		return err
	}
	s.prepared = p
	return nil
}

// Call реализует scripting.Host; Lua не получает файлов/указателей редактора.
func (s *scriptEdit) Call(ctx context.Context, r scripting.Request) ([]scripting.Value, error) {
	switch r.Name {
	case "structured", "base64":
		if s.used || s.request != nil {
			return nil, scripting.ErrAPI
		}
		if r.Name == "structured" && (len(r.Args) != 2 || r.Args[0].Kind != 's' || r.Args[1].Kind != 's') {
			return nil, scripting.ErrAPI
		}
		if r.Name == "base64" && (len(r.Args) != 2 || r.Args[0].Kind != 'b' || r.Args[1].Kind != 'b') {
			return nil, scripting.ErrAPI
		}
		s.request = &r
		return nil, nil
	case "read":
		if len(r.Args) != 0 || s.request != nil {
			return nil, scripting.ErrAPI
		}
		s.used = true
		if err := s.openInput(ctx); err != nil {
			return nil, err
		}
		data := make([]byte, scripting.ChunkBytes)
		n, err := s.input.Read(data)
		if n > 0 {
			return []scripting.Value{scripting.String(string(data[:n]))}, nil
		}
		if err == io.EOF {
			return []scripting.Value{{}}, nil
		}
		return nil, err
	case "write":
		if len(r.Args) != 1 || r.Args[0].Kind != 's' || s.request != nil {
			return nil, scripting.ErrAPI
		}
		s.used = true
		if err := s.begin(ctx); err != nil {
			return nil, err
		}
		if r.Args[0].Bytes == "" {
			return nil, nil
		}
		return nil, s.prepared.appendExact(ctx, []byte(r.Args[0].Bytes))
	}
	return nil, scripting.ErrAPI
}

// execute завершает Lua и только затем разрешает один Commit. core выполняет
// запланированный структурный запрос; nil запрещает его. Ошибка откатывает draft.
func (s *scriptEdit) execute(ctx context.Context, program []byte, core func(scripting.Request) error) (failure error) {
	defer func() {
		s.closeInput()
		if s.prepared != nil && !s.prepared.finished {
			failure = errors.Join(failure, s.prepared.Abort())
		}
	}()
	if err := scripting.Run(ctx, program, s); err != nil {
		return err
	}
	if s.request != nil {
		if s.request.Name == "structured" {
			if core == nil {
				return scripting.ErrAPI
			}
			return core(*s.request)
		}
		if err := s.begin(ctx); err != nil {
			return err
		}
		if err := s.openInput(ctx); err != nil {
			return err
		}
		if err := scripting.TransformBase64(ctx, s.input, preparedWriter{ctx: ctx, edit: s.prepared}, s.request.Args[0].Boolean, s.request.Args[1].Boolean); err != nil {
			return err
		}
	}
	s.closeInput()
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.prepared != nil {
		return s.prepared.Commit(ctx)
	}
	return nil
}

// RunLua исполняет program над выделением либо всем root ревизии expected.
// ctx отменяет VM/I/O, group — ненулевая группа Undo; program≤256 КиБ UTF-8 Lua.
// Чтение/запись идут порциями, EOL и кодировка сохраняются. Все write образуют
// один Commit только после полного успеха; ошибка/Cancel/ReadOnly не меняют root.
// Метод не сохраняет пользовательский файл и не выполняет UI structured команды.
func (e *Editor) RunLua(ctx context.Context, expected document.Revision, group uint64, program []byte) error {
	s, err := newScriptEdit(ctx, e, expected, group)
	if err != nil {
		return err
	}
	return s.execute(ctx, program, nil)
}
