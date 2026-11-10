package session

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"hash"
	"io"
	"math"

	"git.drblez.ru/drblez/uniedit/internal/document"
)

// manifestHeaderBytes — длина заголовка UESM в байтах.
const manifestHeaderBytes = 96

// manifestPageBytes — фиксированная длина hash-защищённой страницы UESP.
const manifestPageBytes = 512

// manifestPayloadBytes — максимальные байты одной порции opaque поля.
const manifestPayloadBytes = 448

// manifestBegin начинает отдельную запись документа.
const manifestBegin = 1

// manifestField несёт порцию поля с tag и byte offset.
const manifestField = 2

// manifestCommit подтверждает hash всех страниц документа.
const manifestCommit = 3

// manifestEnd подтверждает количество документов и hash префикса manifest.
const manifestEnd = 4

// ErrManifestSchema — неподдерживаемая схема manifest; исходник не переписывается.
var ErrManifestSchema = errors.New("неподдерживаемая схема manifest; исходник не переписывается")

// ErrManifestCorrupt — повреждён manifest сеанса.
var ErrManifestCorrupt = errors.New("повреждён manifest сеанса")

// Compatible minor расширяет только field tags и Extra, не структуру pages.
type ManifestHeader struct {
	Generation uint64
	Minor      uint16
	Extra      [48]byte
}

// ManifestSeal содержит Generation, Documents, Bytes и SHA256 записанного
// manifest после Finish+Sync. Hash охватывает заголовок и все страницы,
// включая завершающую; наличие seal не выбирает активное поколение.
type ManifestSeal struct {
	Generation, Documents, Bytes uint64
	SHA256                       [32]byte
}

// ManifestResult сообщает Seal/Header, Complete полной проверки, количества
// Committed/Rejected записей и Uncertain записей при повреждении общего seal.
type ManifestResult struct {
	Seal                           ManifestSeal
	Header                         ManifestHeader
	Complete                       bool
	Committed, Rejected, Uncertain uint64
}

// ManifestSink принимает поток под ctx: BeginDocument(id), Field(tag, byte
// offset, borrowed data, last), затем CommitDocument(id) либо RejectDocument
// (id, cause). Возврат ошибки любого метода останавливает чтение; поля до
// Commit являются draft, data нельзя сохранять без копии.
type ManifestSink interface {
	BeginDocument(context.Context, uint64) error
	Field(context.Context, uint32, uint64, []byte, bool) error
	CommitDocument(context.Context, uint64) error
	RejectDocument(context.Context, uint64, error) error
}

// manifestHeader кодирует известную major схему, compatible minor/Extra и hash заголовка.
func manifestHeader(header ManifestHeader) [manifestHeaderBytes]byte {
	var out [manifestHeaderBytes]byte
	copy(out[:4], "UESM")
	binary.LittleEndian.PutUint16(out[4:6], 1)
	binary.LittleEndian.PutUint16(out[6:8], header.Minor)
	binary.LittleEndian.PutUint64(out[8:16], header.Generation)
	copy(out[16:64], header.Extra[:])
	digest := sha256.Sum256(out[:64])
	copy(out[64:], digest[:])
	return out
}

// manifestPage кодирует одну ограниченную страницу с нулевым резервом и SHA-256.
func manifestPage(kind, flags byte, id uint64, tag uint32, offset uint64, payload []byte) [manifestPageBytes]byte {
	var out [manifestPageBytes]byte
	copy(out[:4], "UESP")
	out[4] = kind
	out[5] = flags
	binary.LittleEndian.PutUint16(out[6:8], uint16(len(payload)))
	binary.LittleEndian.PutUint64(out[8:16], id)
	binary.LittleEndian.PutUint32(out[16:20], tag)
	binary.LittleEndian.PutUint64(out[24:32], offset)
	copy(out[32:480], payload)
	digest := sha256.Sum256(out[:480])
	copy(out[480:], digest[:])
	return out
}

// validManifestPage проверяет длину payload, reserved поля и SHA-256 страницы.
func validManifestPage(page []byte) bool {
	if len(page) != manifestPageBytes || string(page[:4]) != "UESP" || !allZero(page[20:24]) {
		return false
	}
	length := int(binary.LittleEndian.Uint16(page[6:8]))
	if length > manifestPayloadBytes || !allZero(page[32+length:480]) {
		return false
	}
	digest := sha256.Sum256(page[:480])
	return equalHash(digest, page[480:])
}

// Writer имеет один owner; память не растёт с размером сеанса/opaque поля.
// Сначала новый файл поколения; только Finish+Sync выдаёт seal для публикации.
type ManifestWriter struct {
	backend                                       document.PageBackend
	header                                        ManifestHeader
	fileHash, docHash                             hash.Hash
	buffer                                        [64 << 10]byte
	used                                          int
	written, documents, doc, lastDoc, fieldOffset uint64
	lastTag                                       uint32
	inDoc, fieldOpen, failed, sealed              bool
}

// CreateManifest начинает новый manifest header в пустом backend под ctx.
// Возвращает ManifestWriter либо ошибку аргументов/I/O; буферизованные байты
// и поколение ещё не подтверждены, нужен успешный Finish перед публикацией.
func CreateManifest(ctx context.Context, backend document.PageBackend, header ManifestHeader) (*ManifestWriter, error) {
	if ctx == nil || backend == nil || header.Generation == 0 {
		return nil, document.ErrInvalid
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return nil, err
	}
	if size != 0 {
		return nil, document.ErrInvalid
	}
	w := &ManifestWriter{backend: backend, header: header, fileHash: sha256.New()}
	bytes := manifestHeader(header)
	if err = w.append(ctx, bytes[:]); err != nil {
		return nil, err
	}
	_, _ = w.fileHash.Write(bytes[:])
	return w, nil
}

// flush записывает накопленную порцию; short write/ошибка отравляет writer.
func (w *ManifestWriter) flush(ctx context.Context) error {
	if w.used == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		w.failed = true
		return err
	}
	if uint64(w.used) > math.MaxInt64-w.written {
		w.failed = true
		return document.ErrOverflow
	}
	n, err := w.backend.WriteAt(ctx, w.buffer[:w.used], int64(w.written))
	if err != nil || n != w.used {
		w.failed = true
		if err == nil {
			err = io.ErrShortWrite
		}
		return err
	}
	w.written += uint64(n)
	w.used = 0
	return nil
}

// append копирует байты в фиксированный буфер, не удерживая весь manifest в RAM.
func (w *ManifestWriter) append(ctx context.Context, data []byte) error {
	if w.failed || w.sealed {
		return document.ErrStoreFailed
	}
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			w.failed = true
			return err
		}
		n := copy(w.buffer[w.used:], data)
		w.used += n
		data = data[n:]
		if w.used == len(w.buffer) {
			if err := w.flush(ctx); err != nil {
				return err
			}
		}
	}
	return nil
}

// page добавляет страницу к hash файла и при необходимости текущего документа.
func (w *ManifestWriter) page(ctx context.Context, page [manifestPageBytes]byte, documentHash bool) error {
	if err := w.append(ctx, page[:]); err != nil {
		return err
	}
	_, _ = w.fileHash.Write(page[:])
	if documentHash {
		_, _ = w.docHash.Write(page[:])
	}
	return nil
}

// BeginDocument начинает документ id в w под ctx; ID должны возрастать.
// Возвращает ошибку аргументов/порядка/I/O; незавершённый документ нельзя
// считать записью сеанса до CommitDocument.
func (w *ManifestWriter) BeginDocument(ctx context.Context, id uint64) error {
	if w == nil || ctx == nil || w.inDoc || id == 0 || id <= w.lastDoc {
		return document.ErrInvalid
	}
	w.docHash = sha256.New()
	if err := w.page(ctx, manifestPage(manifestBegin, 0, id, 0, 0, nil), true); err != nil {
		return err
	}
	w.doc = id
	w.inDoc = true
	w.lastTag = 0
	w.fieldOffset = 0
	w.fieldOpen = false
	return nil
}

// WriteFieldChunk добавляет data поля tag с точным byte offset под ctx;
// last завершает поле. Порция не больше 448 байт, tags возрастают. Возвращает
// ошибку порядка/аргументов/I/O; data копируется до возврата.
func (w *ManifestWriter) WriteFieldChunk(ctx context.Context, tag uint32, offset uint64, data []byte, last bool) error {
	if w == nil || ctx == nil || !w.inDoc || tag == 0 || len(data) > manifestPayloadBytes || !last && len(data) == 0 {
		return document.ErrInvalid
	}
	flags := byte(0)
	if !w.fieldOpen {
		if tag <= w.lastTag || offset != 0 {
			return document.ErrInvalid
		}
		flags = 1
		w.lastTag = tag
		w.fieldOffset = 0
	} else if tag != w.lastTag {
		return document.ErrInvalid
	}
	if offset != w.fieldOffset || uint64(len(data)) > math.MaxUint64-offset {
		return document.ErrInvalid
	}
	if last {
		flags |= 2
	}
	if err := w.page(ctx, manifestPage(manifestField, flags, w.doc, tag, offset, data), true); err != nil {
		return err
	}
	w.fieldOffset += uint64(len(data))
	w.fieldOpen = !last
	return nil
}

// WriteFieldBytes записывает всё data поля tag под ctx порциями по 448 байт.
// Возвращает ошибку аргументов/порядка/I/O; пустой data создаёт пустое поле,
// переданный slice не удерживается после возврата.
func (w *ManifestWriter) WriteFieldBytes(ctx context.Context, tag uint32, data []byte) error {
	if len(data) == 0 {
		return w.WriteFieldChunk(ctx, tag, 0, nil, true)
	}
	for offset := 0; offset < len(data); {
		count := min(manifestPayloadBytes, len(data)-offset)
		if err := w.WriteFieldChunk(ctx, tag, uint64(offset), data[offset:offset+count], offset+count == len(data)); err != nil {
			return err
		}
		offset += count
	}
	return nil
}

// CommitDocument завершает текущий документ w hash-страницей под ctx.
// Возвращает ошибку незаконченного поля/состояния/I/O; устойчивость всего
// manifest подтверждает отдельный Finish, не этот метод.
func (w *ManifestWriter) CommitDocument(ctx context.Context) error {
	if w == nil || ctx == nil || !w.inDoc || w.fieldOpen {
		return document.ErrInvalid
	}
	if err := w.page(ctx, manifestPage(manifestCommit, 0, w.doc, 0, 0, w.docHash.Sum(nil)), false); err != nil {
		return err
	}
	w.documents++
	w.lastDoc = w.doc
	w.inDoc = false
	return nil
}

// Finish закрывает manifest w, сбрасывает буфер и выполняет Sync под ctx.
// Возвращает ManifestSeal либо ошибку состояния/I/O/Sync/отмены; повторный
// Finish запрещён. Seal ещё требуется проверить/публиковать владельцем сеанса.
func (w *ManifestWriter) Finish(ctx context.Context) (ManifestSeal, error) {
	if w == nil || ctx == nil || w.inDoc || w.failed || w.sealed {
		return ManifestSeal{}, document.ErrInvalid
	}
	var footer [40]byte
	binary.LittleEndian.PutUint64(footer[:8], w.documents)
	copy(footer[8:], w.fileHash.Sum(nil))
	if err := w.page(ctx, manifestPage(manifestEnd, 0, 0, 0, 0, footer[:]), false); err != nil {
		return ManifestSeal{}, err
	}
	if err := w.flush(ctx); err != nil {
		return ManifestSeal{}, err
	}
	if err := w.backend.Sync(ctx); err != nil {
		w.failed = true
		return ManifestSeal{}, err
	}
	seal := ManifestSeal{Generation: w.header.Generation, Documents: w.documents, Bytes: w.written}
	copy(seal.SHA256[:], w.fileHash.Sum(nil))
	w.sealed = true
	return seal, nil
}

// manifestReader читает manifest через фиксированный 64-КиБ cache без загрузки opaque полей целиком.
type manifestReader struct {
	backend     document.PageBackend
	size, start uint64
	used        int
	ready       bool
	buffer      [64 << 10]byte
}

// read заполняет ограниченный запрос из cache либо backend и отвергает короткие/внефайловые диапазоны.
func (r *manifestReader) read(ctx context.Context, data []byte, offset uint64) error {
	if offset > r.size || uint64(len(data)) > r.size-offset {
		return ErrManifestCorrupt
	}
	for len(data) > 0 {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !r.ready || offset < r.start || offset >= r.start+uint64(r.used) {
			r.start = offset / (64 << 10) * (64 << 10)
			count := min(uint64(len(r.buffer)), r.size-r.start)
			n, err := r.backend.ReadAt(ctx, r.buffer[:count], int64(r.start))
			if err != nil && !errors.Is(err, io.EOF) {
				return err
			}
			if uint64(n) != count {
				return ErrManifestCorrupt
			}
			r.used = n
			r.ready = true
		}
		within := offset - r.start
		n := copy(data, r.buffer[within:uint64(r.used)])
		data = data[n:]
		offset += uint64(n)
	}
	return nil
}

// ReadManifest публикует каждый элемент лишь после его checksum; повреждённый
// элемент отклоняется отдельно. Неизвестные compatible fields приходят теми же
// bounded chunks и могут копироваться в новый draft без разбора/потери bytes.
func ReadManifest(ctx context.Context, backend document.PageBackend, sink ManifestSink) (result ManifestResult, failure error) {
	if ctx == nil || backend == nil || sink == nil {
		return result, document.ErrInvalid
	}
	size, err := backend.Size(ctx)
	if err != nil {
		return result, err
	}
	if size < manifestHeaderBytes || size > math.MaxInt64 {
		return result, ErrManifestCorrupt
	}
	result.Header, err = ReadManifestHeader(ctx, backend)
	if err != nil {
		return result, err
	}
	r := manifestReader{backend: backend, size: size}
	header := manifestHeader(result.Header)
	fileHash := sha256.New()
	_, _ = fileHash.Write(header[:])
	var docHash hash.Hash
	var current, lastDoc, fieldOffset, seenCommits uint64
	var lastTag uint32
	var badCause error
	inDoc, fieldOpen, damaged := false, false, false
	reject := func(cause error) error {
		if !inDoc {
			return nil
		}
		id := current
		inDoc = false
		result.Rejected++
		return sink.RejectDocument(ctx, id, cause)
	}
	defer func() {
		if inDoc {
			failure = errors.Join(failure, reject(ErrManifestCorrupt))
		}
	}()
	var page [manifestPageBytes]byte
	for offset := uint64(manifestHeaderBytes); offset < size; offset += manifestPageBytes {
		if size-offset < manifestPageBytes {
			return result, ErrManifestCorrupt
		}
		if err = r.read(ctx, page[:], offset); err != nil {
			return result, err
		}
		if !validManifestPage(page[:]) {
			damaged = true
			if inDoc {
				badCause = ErrManifestCorrupt
			}
			_, _ = fileHash.Write(page[:])
			continue
		}
		kind, flags := page[4], page[5]
		length := binary.LittleEndian.Uint16(page[6:8])
		id := binary.LittleEndian.Uint64(page[8:16])
		tag := binary.LittleEndian.Uint32(page[16:20])
		position := binary.LittleEndian.Uint64(page[24:32])
		body := page[32 : 32+int(length)]
		if kind == manifestEnd {
			if inDoc {
				if err = reject(ErrManifestCorrupt); err != nil {
					return result, err
				}
				damaged = true
			}
			if flags != 0 || id != 0 || tag != 0 || position != 0 || length != 40 || offset+manifestPageBytes != size || binary.LittleEndian.Uint64(body[:8]) != seenCommits || !equalHashBytes(fileHash.Sum(nil), body[8:]) {
				return result, ErrManifestCorrupt
			}
			if damaged {
				return result, ErrManifestCorrupt
			}
			_, _ = fileHash.Write(page[:])
			result.Seal = ManifestSeal{Generation: result.Header.Generation, Documents: seenCommits, Bytes: size}
			copy(result.Seal.SHA256[:], fileHash.Sum(nil))
			result.Complete = true
			return result, nil
		}
		_, _ = fileHash.Write(page[:])
		switch kind {
		case manifestBegin:
			if inDoc {
				if err = reject(ErrManifestCorrupt); err != nil {
					return result, err
				}
				damaged = true
			}
			if flags != 0 || length != 0 || tag != 0 || position != 0 || id == 0 || id <= lastDoc {
				damaged = true
				continue
			}
			current = id
			lastDoc = id
			inDoc = true
			fieldOpen = false
			lastTag = 0
			fieldOffset = 0
			badCause = nil
			docHash = sha256.New()
			_, _ = docHash.Write(page[:])
			if err = sink.BeginDocument(ctx, id); err != nil {
				if ctx.Err() != nil {
					return result, ctx.Err()
				}
				badCause = err
			}
		case manifestField:
			if !inDoc || id != current {
				damaged = true
				continue
			}
			_, _ = docHash.Write(page[:])
			if flags&^byte(3) != 0 || tag == 0 || flags&1 != 0 && (fieldOpen || tag <= lastTag || position != 0) || flags&1 == 0 && (!fieldOpen || tag != lastTag) || position != fieldOffset && flags&1 == 0 || flags&2 == 0 && length == 0 {
				damaged = true
				badCause = ErrManifestCorrupt
				continue
			}
			if flags&1 != 0 {
				lastTag = tag
				fieldOffset = 0
			}
			fieldOpen = flags&2 == 0
			fieldOffset += uint64(length)
			if badCause == nil {
				if err = sink.Field(ctx, tag, position, body, !fieldOpen); err != nil {
					if ctx.Err() != nil {
						return result, ctx.Err()
					}
					badCause = err
				}
			}
		case manifestCommit:
			if !inDoc || id != current {
				damaged = true
				continue
			}
			seenCommits++
			if flags != 0 || tag != 0 || position != 0 || length != 32 || fieldOpen || !equalHashBytes(docHash.Sum(nil), body) {
				damaged = true
				badCause = ErrManifestCorrupt
			}
			if badCause != nil {
				if err = reject(badCause); err != nil {
					return result, err
				}
				continue
			}
			if validator, ok := sink.(interface {
				ValidateDocument(context.Context, uint64) error
			}); ok {
				if err = validator.ValidateDocument(ctx, id); err != nil {
					if ctx.Err() != nil {
						return result, ctx.Err()
					}
					if err = reject(err); err != nil {
						return result, err
					}
					continue
				}
			}
			inDoc = false
			if err = sink.CommitDocument(ctx, id); err != nil {
				result.Uncertain++
				if ctx.Err() != nil {
					return result, ctx.Err()
				}
				continue
			}
			result.Committed++
		default:
			damaged = true
			if inDoc {
				badCause = ErrManifestCorrupt
			}
		}
	}
	return result, ErrManifestCorrupt
}

// equalHashBytes сравнивает две ожидаемые 32-байтовые SHA-256 суммы.
func equalHashBytes(a, b []byte) bool {
	if len(a) != sha256.Size || len(b) != sha256.Size {
		return false
	}
	var hash [sha256.Size]byte
	copy(hash[:], a)
	return equalHash(hash, b)
}

// ReadManifestHeader не пишет destination и не выделяет буфер на размер файла.
// Unknown major проверяется до создания нового поколения при RewriteSession.
func ReadManifestHeader(ctx context.Context, backend document.PageBackend) (ManifestHeader, error) {
	if ctx == nil || backend == nil {
		return ManifestHeader{}, document.ErrInvalid
	}
	var header [manifestHeaderBytes]byte
	if err := readWALExact(ctx, backend, header[:], 0); err != nil {
		return ManifestHeader{}, err
	}
	if string(header[:4]) != "UESM" {
		return ManifestHeader{}, ErrManifestCorrupt
	}
	if binary.LittleEndian.Uint16(header[4:6]) != 1 {
		return ManifestHeader{}, ErrManifestSchema
	}
	digest := sha256.Sum256(header[:64])
	if !equalHash(digest, header[64:]) {
		return ManifestHeader{}, ErrManifestCorrupt
	}

	result := ManifestHeader{Generation: binary.LittleEndian.Uint64(header[8:16]), Minor: binary.LittleEndian.Uint16(header[6:8])}
	copy(result.Extra[:], header[16:64])
	if result.Generation == 0 {
		return ManifestHeader{}, ErrManifestCorrupt
	}
	return result, nil
}
