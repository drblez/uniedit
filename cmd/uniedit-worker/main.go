package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/diagnostics"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/view"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// fileHandler владеет сервисами файлового I/O, Save и экспорта одной роли worker.
type fileHandler struct {
	service *platform.IOService
	saves   *worker.SaveService
	exports *worker.ExportService
}

// Handle выполняет проверенный request под ctx, используя gate для файловых
// вызовов и output для прогресса/порций. Возвращает ответ без транспортного
// заголовка либо ошибку операции; маршруты ограничены закрытым набором команд.
func (h *fileHandler) Handle(ctx context.Context, request worker.Frame, gate platform.IOGate, output *worker.JobOutput) (worker.Frame, error) {
	if request.Header.Command == worker.XPathCommand {
		return worker.ExecuteXPath(ctx, request, h.service, gate, output)
	}
	if request.Header.Command == worker.PlanMatchCommand {
		return worker.PlanMatch(ctx, request, h.service, gate)
	}
	if request.Header.Command == worker.MatchLineCommand {
		return worker.MatchLine(ctx, request, h.service, gate, output)
	}
	if request.Header.Command == worker.MatchGroupsCommand {
		return worker.MatchGroups(ctx, request, h.service, gate, output)
	}
	if worker.IsSaveCommand(request.Header.Command) {
		return h.saves.Handle(ctx, request, gate)
	}
	if worker.IsExportCommand(request.Header.Command) {
		return h.exports.Handle(ctx, request, gate)
	}
	if request.Header.Command == worker.LexBaselineCommand {
		return h.lexBaseline(ctx, request, gate, output)
	}
	if request.Header.Kind == worker.ReadViewportMessage {
		return h.readViewport(ctx, request, output)
	}
	reply, err := h.service.Execute(ctx, gate, platform.ServiceRequest{Command: platform.Command(request.Header.Command), Handle: request.Header.Handle, Offset: request.Header.Offset, ReadBytes: request.Header.ReadBytes, Payload: request.Payload})
	return worker.Frame{Header: worker.Header{Handle: reply.Handle, EOF: reply.EOF}, Payload: reply.Payload}, err
}

// viewportArgs связывает версионный запрос страницы и raw диапазон её источника.
type viewportArgs struct {
	Request view.ViewportRequest
	Raw     view.RawProjection
}

// readViewport проверяет заголовок/диапазон, строит ограниченную страницу и передаёт фрагменты с provenance.
func (h *fileHandler) readViewport(ctx context.Context, request worker.Frame, output *worker.JobOutput) (worker.Frame, error) {
	var args viewportArgs
	decoder := json.NewDecoder(bytes.NewReader(request.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&args); err != nil {
		return worker.Frame{}, platform.ErrInvalid
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return worker.Frame{}, platform.ErrInvalid
	}
	if uint64(args.Request.DocumentID) != request.Header.DocumentID || uint64(args.Request.RootID) != request.Header.RootID || uint64(args.Request.Revision) != request.Header.ExpectedRevision || args.Request.WindowGeneration != request.Header.WindowGeneration {
		return worker.Frame{}, platform.ErrInvalid
	}
	file, err := h.service.ProjectionFile(request.Header.Handle)
	if err != nil {
		return worker.Frame{}, err
	}
	size, err := file.Size(ctx)
	if err != nil {
		return worker.Frame{}, err
	}
	if args.Raw.FileStart > size || args.Raw.Length > size-args.Raw.FileStart {
		return worker.Frame{}, platform.ErrInvalid
	}
	page, err := view.ReadProjection(ctx, file, args.Request, args.Raw, func(bytes uint64) error { return output.Progress(bytes, 0, time.Now()) })
	if err != nil {
		return worker.Frame{}, err
	}
	for i, fragment := range page.Fragments {
		payload, err := json.Marshal(struct {
			Index    int
			Fragment view.Fragment
			Segment  document.WindowSegment
		}{i, fragment, page.WindowMap.Segments[i]})
		if err != nil {
			return worker.Frame{}, err
		}
		if err = output.Emit(worker.ViewportMessage, payload); err != nil {
			return worker.Frame{}, err
		}
	}
	payload, err := json.Marshal(struct {
		Bytes, Length uint64
		More          bool
		EmptyAnchor   document.DocPosition
		Fragments     int
	}{page.Bytes, page.WindowMap.Length, page.More, page.WindowMap.EmptyAnchor, len(page.Fragments)})
	return worker.Frame{Payload: payload}, err
}

// main завершает worker кодом run, не запуская Qt event loop.
func main() { os.Exit(run()) }

// run проверяет закрытую роль, устанавливает ограничения и обслуживает IPC; panic переводится в безопасную диагностику.
func run() (exitCode int) {
	defer func() {
		if recover() != nil {
			trace := diagnostics.CaptureTrace(1)
			payload, err := json.Marshal(trace)
			if err == nil {
				fmt.Fprintln(os.Stderr, string(payload))
			} else {
				fmt.Fprintln(os.Stderr, "внутренняя ошибка worker")
			}
			exitCode = 1
		}
	}()
	if len(os.Args) != 3 || os.Args[1] != "--role" {
		fmt.Fprintln(os.Stderr, "использование: uniedit-worker --role Bulk|Viewport|State")
		return 2
	}
	role := worker.Role(os.Args[2])
	service := platform.NewIOService(platform.ServicePolicy{ReadOnly: role == worker.ViewportRole, StateWriter: role == worker.StateRole})
	server, err := worker.NewServer(role, &fileHandler{service: service, saves: &worker.SaveService{Role: role, IO: service}, exports: &worker.ExportService{Role: role}})
	if err != nil {
		fmt.Fprintln(os.Stderr, "недопустимая роль worker")
		return 2
	}
	if err = platform.InitializeWorkerRole(string(role)); err != nil {
		fmt.Fprintln(os.Stderr, "не удалось установить роль worker")
		return 1
	}
	if err = server.Run(context.Background(), os.Stdin, os.Stdout); err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, "ошибка протокола или выполнения worker")
		return 1
	}
	return 0
}
