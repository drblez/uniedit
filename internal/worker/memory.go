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

// RequestMemory запрашивает измерение GUI и четырёх физических worker PID.
// ctx задаёт отмену, operationID должен быть ненулевым. Возвращает State ticket
// для приёма измерения либо ошибку готовности/протокола/очереди; сам не резервирует
// память. До запроса снимает кредиты owners с подтверждённым поздним Wait.
func (p *Pool) RequestMemory(ctx context.Context, operationID uint64) (PoolTicket, error) {
	if operationID == 0 {
		return PoolTicket{}, ErrProtocol
	}
	// Поздний Wait мог подтвердить выход quarantined owner между измерениями.
	// Его прежний кредит снимается до следующего решения governor о RAM.
	p.CollectExitedAdmissions()
	snapshots := p.Snapshots()
	pids := []int{os.Getpid()}
	for _, snapshot := range snapshots {
		// Перезапускающийся или ещё не готовый worker не входит в замер: снимок
		// нужен для выбора режима, и его отсутствие переводило бы документ в
		// Windowed до конца сеанса. Его RSS учтётся в следующем замере.
		if !snapshot.Alive || snapshot.PID == 0 || !snapshot.Ready && !snapshot.Stalled {
			continue
		}
		pids = append(pids, snapshot.PID)
	}
	payload, err := json.Marshal(platform.MemoryArgs{PIDs: pids})
	if err != nil {
		return PoolTicket{}, ErrProtocol
	}
	return p.Submit(ctx, StateRole, []ResourceKey{{Known: true, Generation: 1, SystemMetadata: true}}, Frame{Header: Header{Kind: StartMessage, OperationID: operationID, Command: string(platform.MemoryCommand)}, Payload: payload})
}

// AcceptMeasurement проверяет result завершённого MemoryCommand относительно
// текущего времени now. Возвращает ошибку транспорта/протокола/несогласованного
// снимка, иначе nil после обновления governor. Снимок включает GUI и от нуля до
// четырёх готовых workers. Возраст снимка не ограничен: снимок выбирает режим и
// размер порции, а задержка ответа при занятом GUI не должна отклонять операцию.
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
	if info.StartedAt.IsZero() || info.ObservedAt.Before(info.StartedAt) || now.Before(info.ObservedAt) || info.ProcessCount < 1 || info.ProcessCount > 5 || info.PhysicalBytes == 0 || info.AvailableBytes > info.PhysicalBytes {
		return ErrStaleMemory
	}
	return g.UpdateMemory(MemorySnapshot{AvailableBytes: info.AvailableBytes, RSSBytes: info.RSSBytes, ObservedAt: info.StartedAt})
}
