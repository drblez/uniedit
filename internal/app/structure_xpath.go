package app

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"strings"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/structured"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

// xpathAction фиксирует текущий XML snapshot, принимает namespaces и выполняет
// запрос только в controlled worker. Ошибка не меняет прежнюю готовую выдачу.
func (o *desktopOwner) xpathAction(ctx context.Context, r *desktopRecord) error {
	state := r.source.Document.Snapshot()
	if r.structure == nil || r.structure.format != "xml" || r.structure.tree.Check(state.RootID, state.Revision) != nil {
		_, err := o.structureAction(ctx, r, qt.XMLTreeAction)
		if err != nil {
			return err
		}
	}
	query, accepted, err := o.promptSearchMode(ctx, r, 10)
	if err != nil || !accepted {
		return err
	}
	defer query.memory.Release()
	namespaces := map[string]string{}
	if strings.TrimSpace(query.Replacement) != "" {
		if json.Unmarshal([]byte(query.Replacement), &namespaces) != nil {
			return structured.ErrXPath
		}
	}
	request := structured.XPathRequest{Expression: query.Pattern, Namespaces: namespaces, SourceEncoding: string(state.Format.Encoding)}
	return o.structureSession(ctx, r, "", func(st *desktopStructure, d *worker.RemoteDirectory, input, _ *worker.RemoteFile, memory *structuredBudget) (failure error) {
		generation, err := o.structureGeneration()
		if err != nil {
			return err
		}
		estimate := uint64(len(query.Pattern) + len(query.Replacement))
		if estimate > (math.MaxUint64-(1<<20))/16 {
			return worker.ErrNoMemory
		}
		release, err := memory.reserve(ctx, estimate*16+1<<20)
		if err != nil {
			return err
		}
		defer release()
		definition, err := json.Marshal(request)
		if err != nil {
			return structured.ErrXPath
		}
		pattern, err := d.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 3, Generation: generation}, platform.CreateNew)
		if err != nil {
			return err
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			failure = errors.Join(failure, pattern.Close(cleanup))
		}()
		output, err := d.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 4, Generation: generation}, platform.CreateNew)
		if err != nil {
			return err
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			failure = errors.Join(failure, output.Close(cleanup))
		}()
		for offset := 0; offset < len(definition); {
			end := min(len(definition), offset+64<<10)
			if err = writeStructureFile(ctx, pattern, definition[offset:end], uint64(offset)); err != nil {
				return err
			}
			offset = end
		}
		if err = pattern.Sync(ctx); err != nil {
			return err
		}
		if st.inputBytes > (math.MaxUint64-(8<<20))/1024 || uint64(len(definition)) > (math.MaxUint64-(8<<20)-st.inputBytes*1024)/1024 {
			return worker.ErrNoMemory
		}
		credit := st.inputBytes*1024 + uint64(len(definition))*1024 + 8<<20
		admitted, err := memory.reserve(ctx, credit)
		if err != nil {
			return err
		}
		defer admitted()
		if query.BudgetSeconds == 0 || query.BudgetSeconds > uint64(math.MaxInt64/int64(time.Second)) {
			return structured.ErrXPath
		}
		result, err := worker.RunRemoteXPath(ctx, input, pattern, output, credit, time.Duration(query.BudgetSeconds)*time.Second, nil)
		if err != nil {
			return err
		}
		var summary struct {
			structured.XPathSummary
			ScalarBytes uint64
		}
		if json.Unmarshal(result.Frame.Payload, &summary) != nil || summary.Scalar != "" {
			return worker.ErrProtocol
		}
		size, err := output.Size(ctx)
		if err != nil {
			return err
		}
		switch summary.Kind {
		case "nodes":
			if summary.ScalarBytes != 0 || summary.Count > math.MaxInt64/24 || size != summary.Count*24 {
				return worker.ErrProtocol
			}
		case "string", "number", "boolean":
			if summary.Count != 0 || size != summary.ScalarBytes {
				return worker.ErrProtocol
			}
		default:
			return worker.ErrProtocol
		}
		if err = d.SyncCache(ctx); err != nil {
			return err
		}
		st.xpathGeneration = generation
		st.xpathRows = summary.Count
		st.xpathKind = summary.Kind
		st.scalarBytes = summary.ScalarBytes
		st.xpathVisible = true
		return o.xpathPage(ctx, r, st, d, 0)
	})
}

// xpathOutput открывает только опубликованное output generation текущего запроса.
func xpathOutput(ctx context.Context, st *desktopStructure, d *worker.RemoteDirectory) (*worker.RemoteFile, error) {
	return d.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: 4, Generation: st.xpathGeneration}, platform.ReadOnly)
}

// xpathHit читает ровно один проверенный disk record, не весь набор узлов.
func (o *desktopOwner) xpathHit(ctx context.Context, st *desktopStructure, d *worker.RemoteDirectory, ordinal uint64) (hit structured.XPathHit, failure error) {
	if st.xpathKind != "nodes" || ordinal >= st.xpathRows || ordinal > math.MaxInt64/24 {
		return hit, structured.ErrTreeStale
	}
	file, err := xpathOutput(ctx, st, d)
	if err != nil {
		return hit, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		failure = errors.Join(failure, file.Close(cleanup))
	}()
	var data [24]byte
	n, err := file.ReadAt(ctx, data[:], int64(ordinal*24))
	if err != nil || n != 24 {
		return hit, errors.Join(err, io.ErrUnexpectedEOF)
	}
	hit.Start = binary.LittleEndian.Uint64(data[:])
	hit.End = binary.LittleEndian.Uint64(data[8:])
	kind := binary.LittleEndian.Uint64(data[16:])
	if hit.Start > hit.End || hit.End > st.inputBytes || kind < 1 || kind > 5 {
		return hit, worker.ErrProtocol
	}
	hit.Kind = []string{"", "element", "attribute", "text", "comment", "document"}[kind]
	return hit, nil
}

// xpathPage показывает bounded диапазон готовой выдачи с точными source offsets.
func (o *desktopOwner) xpathPage(ctx context.Context, r *desktopRecord, st *desktopStructure, d *worker.RemoteDirectory, first uint64) (failure error) {
	total := st.xpathRows
	if st.xpathKind != "nodes" {
		total = 1
	}
	if first > total {
		return structured.ErrTreeCorrupt
	}
	rows := make([]qt.StructureRow, 0, 128)
	if st.xpathKind != "nodes" && first == 0 {
		file, err := xpathOutput(ctx, st, d)
		if err != nil {
			return err
		}
		defer func() {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
			defer cancel()
			failure = errors.Join(failure, file.Close(cleanup))
		}()
		data := make([]byte, int(min(st.scalarBytes, uint64(516))))
		n, err := file.ReadAt(ctx, data, 0)
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		data = data[:n]
		rows = append(rows, qt.StructureRow{ID: structureNumber(xpathNodeBit), Kind: "value", Name: structurePreview(string(data))})
	} else {
		for ordinal := first; ordinal < total && ordinal-first < 128; ordinal++ {
			hit, err := o.xpathHit(ctx, st, d, ordinal)
			if err != nil {
				return err
			}
			rows = append(rows, qt.StructureRow{ID: structureNumber(xpathNodeBit | ordinal), Kind: hit.Kind, Name: hit.Kind + " [" + structureNumber(hit.Start) + ", " + structureNumber(hit.End) + ")"})
		}
	}
	st.xpathVisible = true
	data, err := o.structurePayload(r, st, 0, 0, first, total, "XPath · "+st.xpathKind, rows)
	if err != nil {
		return err
	}
	return o.publishStructure(ctx, data)
}

// copyXPathScalar читает полный UTF-8 результат, включая скрытый хвост preview.
func (o *desktopOwner) copyXPathScalar(ctx context.Context, st *desktopStructure, d *worker.RemoteDirectory) (failure error) {
	file, err := xpathOutput(ctx, st, d)
	if err != nil {
		return err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		failure = errors.Join(failure, file.Close(cleanup))
	}()
	return o.copyStructureText(ctx, st.scalarBytes, func(emit func([]byte) error) error {
		buffer := make([]byte, 64<<10)
		for offset := uint64(0); offset < st.scalarBytes; {
			count := min(uint64(len(buffer)), st.scalarBytes-offset)
			n, e := file.ReadAt(ctx, buffer[:count], int64(offset))
			if e != nil || uint64(n) != count {
				return errors.Join(e, io.ErrUnexpectedEOF)
			}
			if e = emit(buffer[:count]); e != nil {
				return e
			}
			offset += count
		}
		return nil
	})
}
