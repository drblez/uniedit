package session

import (
	"encoding/binary"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"git.drblez.ru/drblez/uniedit/internal/view"
)

// SessionStateField — tag фиксированного 512-байтового состояния документа.
const SessionStateField = 1

// SessionSourcePathField — tag потокового UTF-8 пути источника без NUL.
const SessionSourcePathField = 2

// Source paths/opaque extensions хранятся отдельно потоковыми fields manifest.
// Здесь только фиксированная metadata: нет текста, полного перечня stores или
// неограниченного RawMessage. Catalogue — disk ref, не RAM копия root tree.
type SessionDocument struct {
	Document                                   document.DocumentSnapshot
	Root, History, SavedRoot, Catalogue        document.PageRef
	SavedFormat                                document.Format
	RecoveryGeneration, WALID, DurableSequence uint64
	Source                                     source.SourceVersion
	View                                       view.ViewState
	SourceRoot                                 bool
}

// Validate проверяет согласованность s: версии, формат, режим/проекцию,
// source binding, позиции и dirty/savepoint. Возвращает ErrInvalid либо
// ошибку версии источника; существование/hash физических файлов не проверяет.
func (s SessionDocument) Validate() error {
	d := s.Document
	if d.ID == 0 || d.RootID == 0 || d.Revision == 0 || d.SaveRevision == 0 || d.SaveRevision > d.Revision || !d.Mode.Valid() || !d.Recovery.Valid() || d.Format.Validate() != nil || s.SavedFormat.Validate() != nil || s.View.Validate() != nil || s.View.DocumentID != d.ID || s.View.RootID != d.RootID || s.View.Revision != d.Revision {
		return document.ErrInvalid
	}
	if !s.View.Selection.Active && s.View.Selection.Range != (document.DocRange{}) {
		return document.ErrInvalid
	}
	if d.Mode == document.Browse {
		if s.View.Mode != view.Browse || s.View.Projection != view.NoNativeBuffer {
			return document.ErrInvalid
		}
	} else {
		projection := view.Full
		if d.Mode == document.EditWindowed {
			projection = view.Windowed
		}
		if s.View.Mode != view.Edit || s.View.Projection != projection {
			return document.ErrInvalid
		}
	}
	if d.SourceID == 0 {
		if s.Source != (source.SourceVersion{}) {
			return document.ErrInvalid
		}
	} else if s.Source.Validate() != nil {
		return source.ErrInvalidSource
	}
	if s.SourceRoot {
		if d.Mode != document.Browse || d.SourceID == 0 || d.Dirty || d.HistoryID != 0 || s.Root != (document.PageRef{}) || s.History != (document.PageRef{}) || s.SavedRoot != (document.PageRef{}) || s.Catalogue != (document.PageRef{}) || s.RecoveryGeneration != 0 || s.WALID != 0 || s.DurableSequence != 0 || d.Recovery != document.NoRecovery && d.Recovery != document.PreparingBase {
			return document.ErrInvalid
		}
	} else {
		if !validRef(s.Root) || s.Root.ID != uint64(d.RootID) || !validRef(s.History) || !validRef(s.SavedRoot) || !validRef(s.Catalogue) || d.HistoryID == 0 || s.RecoveryGeneration == 0 || s.WALID == 0 || s.DurableSequence == 0 || d.Recovery == document.NoRecovery || d.Recovery == document.PreparingBase {
			return document.ErrInvalid
		}
		if s.Root.ID == s.SavedRoot.ID && s.Root != s.SavedRoot {
			return document.ErrInvalid
		}
		if d.Dirty != (s.Root != s.SavedRoot || d.Format != s.SavedFormat) {
			return document.ErrInvalid
		}
	}
	return nil
}

// sessionEncodingCode переводит поддержанную кодировку в стабильный schema-1 код, неизвестную — в ноль.
func sessionEncodingCode(e document.Encoding) byte {
	switch e {
	case document.UTF8:
		return 1
	case document.UTF16LE:
		return 2
	case document.UTF16BE:
		return 3
	case document.CP1251:
		return 4
	case document.CP1252:
		return 5
	case document.KOI8R:
		return 6
	case document.CP866:
		return 7
	}
	return 0
}

// sessionEncoding восстанавливает кодировку по schema-1 коду, неизвестный код — в пустое имя.
func sessionEncoding(code byte) document.Encoding {
	switch code {
	case 1:
		return document.UTF8
	case 2:
		return document.UTF16LE
	case 3:
		return document.UTF16BE
	case 4:
		return document.CP1251
	case 5:
		return document.CP1252
	case 6:
		return document.KOI8R
	case 7:
		return document.CP866
	}
	return ""
}

// sessionEOLCode переводит LF/CRLF/CR в стабильный schema-1 код.
func sessionEOLCode(e document.EOL) byte {
	switch e {
	case document.LF:
		return 1
	case document.CRLF:
		return 2
	case document.CR:
		return 3
	}
	return 0
}

// sessionEOL восстанавливает окончание строки, неизвестный код — в пустое значение.
func sessionEOL(code byte) document.EOL {
	switch code {
	case 1:
		return document.LF
	case 2:
		return document.CRLF
	case 3:
		return document.CR
	}
	return ""
}

// putPosition кодирует root, ordinal piece и raw offset без сужения uint64.
func putPosition(data []byte, p document.DocPosition) {
	binary.LittleEndian.PutUint64(data[:8], uint64(p.RootID))
	binary.LittleEndian.PutUint64(data[8:16], uint64(p.PieceID))
	binary.LittleEndian.PutUint64(data[16:24], p.Offset)
}

// getPosition декодирует фиксированную координату; семантику проверяет владелец root.
func getPosition(data []byte) document.DocPosition {
	return document.DocPosition{RootID: document.RootID(binary.LittleEndian.Uint64(data[:8])), PieceID: document.PieceID(binary.LittleEndian.Uint64(data[8:16])), Offset: binary.LittleEndian.Uint64(data[16:24])}
}

// Fixed field 512 bytes, схема 1. Compatible расширения используют новые tags,
// а не меняют смысл reserved bits/полей. Все offsets записываются как uint64.
func EncodeSessionDocument(s SessionDocument) (out [512]byte, failure error) {
	if err := s.Validate(); err != nil {
		return out, err
	}
	binary.LittleEndian.PutUint16(out[:2], 1)
	flags := uint32(0)
	if s.Document.Dirty {
		flags |= 1
	}
	if s.Document.Format.BOM {
		flags |= 2
	}
	if s.SavedFormat.BOM {
		flags |= 4
	}
	if s.View.Selection.Active {
		flags |= 8
	}
	if s.Source.HasFullHash {
		flags |= 16
	}
	if s.SourceRoot {
		flags |= 32
	}
	binary.LittleEndian.PutUint32(out[4:8], flags)
	for i, value := range []uint64{uint64(s.Document.ID), uint64(s.Document.RootID), uint64(s.Document.HistoryID), s.Document.SourceID, uint64(s.Document.Revision), uint64(s.Document.SaveRevision)} {
		binary.LittleEndian.PutUint64(out[8+i*8:16+i*8], value)
	}
	switch s.Document.Mode {
	case document.Browse:
		out[56] = 1
	case document.EditFull:
		out[56] = 2
	case document.EditWindowed:
		out[56] = 3
	}
	out[57] = sessionEncodingCode(s.Document.Format.Encoding)
	out[58] = sessionEOLCode(s.Document.Format.InsertionEOL)
	switch s.Document.Recovery {
	case document.NoRecovery:
		out[59] = 1
	case document.PreparingBase:
		out[59] = 2
	case document.Protected:
		out[59] = 3
	case document.Lagging:
		out[59] = 4
	case document.ProtectionFailed:
		out[59] = 5
	}
	out[60] = sessionEncodingCode(s.SavedFormat.Encoding)
	out[61] = sessionEOLCode(s.SavedFormat.InsertionEOL)
	if s.View.Mode == view.Browse {
		out[62] = 1
	} else {
		out[62] = 2
	}
	switch s.View.Projection {
	case view.NoNativeBuffer:
		out[63] = 1
	case view.Full:
		out[63] = 2
	case view.Windowed:
		out[63] = 3
	}
	for i, ref := range []document.PageRef{s.Root, s.History, s.SavedRoot, s.Catalogue} {
		putRef(out[64+i*40:104+i*40], ref)
	}
	for i, value := range []uint64{s.RecoveryGeneration, s.WALID, s.DurableSequence, s.Source.Generation, s.Source.Identity.VolumeID, s.Source.Identity.FileHigh, s.Source.Identity.FileLow, s.Source.Size, uint64(s.Source.Modified.Seconds)} {
		binary.LittleEndian.PutUint64(out[224+i*8:232+i*8], value)
	}
	binary.LittleEndian.PutUint32(out[296:300], s.Source.Modified.Nanoseconds)
	switch s.Source.Identity.System {
	case "Linux":
		out[300] = 1
	case "Windows":
		out[300] = 2
	case "Darwin":
		out[300] = 3
	}
	copy(out[304:336], s.Source.FullHash[:])
	for i, value := range []uint64{uint64(s.View.ID), uint64(s.View.DocumentID), uint64(s.View.RootID), uint64(s.View.Revision), s.View.FilterID, s.View.ThemeID} {
		binary.LittleEndian.PutUint64(out[336+i*8:344+i*8], value)
	}
	positions := []document.DocPosition{s.View.Cursor, s.View.Viewport, {}, {}}
	if s.View.Selection.Active {
		positions[2] = s.View.Selection.Range.Start
		positions[3] = s.View.Selection.Range.End
	}
	for i, p := range positions {
		putPosition(out[384+i*24:408+i*24], p)
	}
	return out, nil
}

// DecodeSessionDocument разбирает ровно 512 байтов data schema 1.
// Возвращает SessionDocument либо ошибку схемы/резерва/согласованности;
// неизвестные поля не переосмысляются, physical refs проверяются отдельно.
func DecodeSessionDocument(data []byte) (s SessionDocument, failure error) {
	if len(data) != 512 || binary.LittleEndian.Uint16(data[:2]) != 1 || !allZero(data[2:4]) || !allZero(data[301:304]) || !allZero(data[480:]) {
		return s, ErrManifestCorrupt
	}
	flags := binary.LittleEndian.Uint32(data[4:8])
	if flags&^uint32(63) != 0 {
		return s, ErrManifestCorrupt
	}
	s.Document = document.DocumentSnapshot{ID: document.DocumentID(binary.LittleEndian.Uint64(data[8:16])), RootID: document.RootID(binary.LittleEndian.Uint64(data[16:24])), HistoryID: document.HistoryID(binary.LittleEndian.Uint64(data[24:32])), SourceID: binary.LittleEndian.Uint64(data[32:40]), Revision: document.Revision(binary.LittleEndian.Uint64(data[40:48])), SaveRevision: document.Revision(binary.LittleEndian.Uint64(data[48:56])), Dirty: flags&1 != 0}
	switch data[56] {
	case 1:
		s.Document.Mode = document.Browse
	case 2:
		s.Document.Mode = document.EditFull
	case 3:
		s.Document.Mode = document.EditWindowed
	}
	s.Document.Format = document.Format{Encoding: sessionEncoding(data[57]), BOM: flags&2 != 0, InsertionEOL: sessionEOL(data[58])}
	switch data[59] {
	case 1:
		s.Document.Recovery = document.NoRecovery
	case 2:
		s.Document.Recovery = document.PreparingBase
	case 3:
		s.Document.Recovery = document.Protected
	case 4:
		s.Document.Recovery = document.Lagging
	case 5:
		s.Document.Recovery = document.ProtectionFailed
	}
	s.SavedFormat = document.Format{Encoding: sessionEncoding(data[60]), BOM: flags&4 != 0, InsertionEOL: sessionEOL(data[61])}
	switch data[62] {
	case 1:
		s.View.Mode = view.Browse
	case 2:
		s.View.Mode = view.Edit
	}
	switch data[63] {
	case 1:
		s.View.Projection = view.NoNativeBuffer
	case 2:
		s.View.Projection = view.Full
	case 3:
		s.View.Projection = view.Windowed
	}
	s.Root = getRef(data[64:104])
	s.History = getRef(data[104:144])
	s.SavedRoot = getRef(data[144:184])
	s.Catalogue = getRef(data[184:224])
	s.RecoveryGeneration = binary.LittleEndian.Uint64(data[224:232])
	s.WALID = binary.LittleEndian.Uint64(data[232:240])
	s.DurableSequence = binary.LittleEndian.Uint64(data[240:248])
	s.Source = source.SourceVersion{Generation: binary.LittleEndian.Uint64(data[248:256]), Identity: source.FileIdentity{VolumeID: binary.LittleEndian.Uint64(data[256:264]), FileHigh: binary.LittleEndian.Uint64(data[264:272]), FileLow: binary.LittleEndian.Uint64(data[272:280])}, Size: binary.LittleEndian.Uint64(data[280:288]), Modified: source.Timestamp{Seconds: int64(binary.LittleEndian.Uint64(data[288:296])), Nanoseconds: binary.LittleEndian.Uint32(data[296:300])}, HasFullHash: flags&16 != 0}
	switch data[300] {
	case 1:
		s.Source.Identity.System = "Linux"
	case 2:
		s.Source.Identity.System = "Windows"
	case 3:
		s.Source.Identity.System = "Darwin"
	case 0:
	default:
		return s, ErrManifestCorrupt
	}
	copy(s.Source.FullHash[:], data[304:336])
	s.SourceRoot = flags&32 != 0
	s.View.ID = view.ViewID(binary.LittleEndian.Uint64(data[336:344]))
	s.View.DocumentID = document.DocumentID(binary.LittleEndian.Uint64(data[344:352]))
	s.View.RootID = document.RootID(binary.LittleEndian.Uint64(data[352:360]))
	s.View.Revision = document.Revision(binary.LittleEndian.Uint64(data[360:368]))
	s.View.FilterID = binary.LittleEndian.Uint64(data[368:376])
	s.View.ThemeID = binary.LittleEndian.Uint64(data[376:384])
	s.View.Cursor = getPosition(data[384:408])
	s.View.Viewport = getPosition(data[408:432])
	s.View.Selection = view.Selection{Active: flags&8 != 0, Range: document.DocRange{Start: getPosition(data[432:456]), End: getPosition(data[456:480])}}
	if !s.View.Selection.Active && (!allZero(data[432:480])) {
		return s, ErrManifestCorrupt
	}
	return s, s.Validate()
}
