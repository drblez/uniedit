package worker

import (
	"context"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/platform"
)

func TestSavePublicationEvidenceSurvivesRPCOnlyForSameCapability(t *testing.T) {
	for _, scenario := range []string{"same", "other-operation", "other-handle"} {
		t.Run(scenario, func(t *testing.T) {
			child := simulatedChild(false)
			var token uint64
			child.handler = handlerFunc(func(ctx context.Context, request Frame, gate platform.IOGate, _ *JobOutput) (Frame, error) {
				switch request.Header.Command {
				case SaveOpenCommand:
					return Frame{Header: Header{Handle: 777}}, nil
				case SavePublishCommand:
					var err error
					token, err = gate.AcquireFile(ctx)
					if err != nil {
						return Frame{}, err
					}
					if err = gate.Do(ctx, platform.IOCall{Kind: platform.OpenCall, Handle: token}, func() error { return nil }); err != nil {
						return Frame{}, err
					}
					err = gate.Do(ctx, platform.IOCall{Kind: platform.RenameCall, Handle: token, Publishing: true}, func() error { return nil })
					return Frame{}, err
				case SaveSyncCommand:
					err := gate.Do(ctx, platform.IOCall{Kind: platform.SyncCall, Handle: token, ConfirmsDurability: true}, func() error { return nil })
					return Frame{}, err
				default:
					return Frame{}, nil
				}
			})
			supervisor, err := NewSupervisor(StateRole, func() (ChildProcess, error) { return child, nil }, DefaultIOPolicy())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				supervisor.Stop()
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := supervisor.Wait(ctx); err != nil {
					t.Error(err)
				}
			})
			call := func(request, operation, handle uint64, command string) CallResult {
				t.Helper()
				future, err := supervisor.Submit(context.Background(), Frame{Header: Header{Kind: StartMessage, Role: StateRole, RequestID: request, OperationID: operation, Handle: handle, Command: command}})
				if err != nil {
					t.Fatal(err)
				}
				return awaitResult(t, future)
			}
			if result := call(1, 7, 0, SaveOpenCommand); result.Err != nil {
				t.Fatal(result.Err)
			}
			if result := call(2, 7, 777, SavePublishCommand); result.Err != nil || !result.IO.PublicationConfirmed || result.IO.DurabilityConfirmed {
				t.Fatal(result)
			}
			// Между Save RPC может пройти WAL/другая State операция.
			if result := call(3, 99, 0, "Barrier"); result.Err != nil {
				t.Fatal(result)
			}
			operation, handle := uint64(7), uint64(777)
			if scenario == "other-operation" {
				operation++
			}
			if scenario == "other-handle" {
				handle++
			}
			result := call(4, operation, handle, SaveSyncCommand)
			if scenario == "same" {
				if result.Err != nil || !result.IO.PublicationConfirmed || !result.IO.DurabilityConfirmed {
					t.Fatal(result)
				}
			} else if result.Err == nil || result.IO.DurabilityConfirmed {
				t.Fatal("чужой Sync получил evidence", result)
			}
		})
	}
}

func TestSaveStepErrorKeepsEstablishedPublication(t *testing.T) {
	frame, err := saveReply(7, platform.SavePublished, 0, context.Canceled)
	if err != nil {
		t.Fatal(err)
	}
	reply, err := decodeSaveStep(CallResult{Frame: frame}, 7, 99)
	if err == nil || reply.Publication != platform.SavePublished {
		t.Fatal(reply, err)
	}
}
