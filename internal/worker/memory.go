package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"io"
	"os"
	"time"
)

func (p *Pool) RequestMemory(ctx context.Context, operationID uint64) (PoolTicket, error) {
	if operationID == 0 {
		return PoolTicket{}, ErrProtocol
	}
	snapshots := p.Snapshots()
	pids := []int{os.Getpid()}
	for _, snapshot := range snapshots {
		if !snapshot.Alive || snapshot.PID == 0 || !snapshot.Ready && !snapshot.Stalled {
			return PoolTicket{}, ErrStaleMemory
		}
		pids = append(pids, snapshot.PID)
	}
	payload, err := json.Marshal(platform.MemoryArgs{PIDs: pids})
	if err != nil {
		return PoolTicket{}, ErrProtocol
	}
	return p.Submit(ctx, StateRole, []ResourceKey{{Known: true, Generation: 1, SystemMetadata: true}}, Frame{Header: Header{Kind: StartMessage, OperationID: operationID, Command: string(platform.MemoryCommand)}, Payload: payload})
}

func (g *MemoryGovernor) AcceptMeasurement(result CallResult, now time.Time) error {
	if result.Err != nil {
		return result.Err
	}
	if result.Frame.Header.Kind != CompletedMessage || result.Frame.Header.Command != string(platform.MemoryCommand) {
		return ErrProtocol
	}
	var info platform.MemoryInfo
	decoder := json.NewDecoder(bytes.NewReader(result.Frame.Payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&info); err != nil {
		return ErrProtocol
	}
	var extra any
	if err := decoder.Decode(&extra); err != io.EOF {
		return ErrProtocol
	}
	if info.StartedAt.IsZero() || info.ObservedAt.Before(info.StartedAt) || now.Before(info.ObservedAt) || now.Sub(info.StartedAt) > g.config.MaxSnapshotAge || info.ProcessCount != 5 || info.PhysicalBytes == 0 || info.AvailableBytes > info.PhysicalBytes {
		return ErrStaleMemory
	}
	return g.UpdateMemory(MemorySnapshot{AvailableBytes: info.AvailableBytes, RSSBytes: info.RSSBytes, ObservedAt: info.StartedAt})
}
