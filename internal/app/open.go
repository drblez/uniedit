package app

import (
	"context"
	"math"
	"sync"

	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
)

// OpenDocuments — индекс вкладок, а не второй владелец текста. Inspector и
// подготовка base/WAL работают вне mutex. Pending identity резервируется до
// создания буфера; параллельное открытие того же файла получает Busy до Complete.
// Индекс хранит одну запись на реально открытую вкладку, без лимита их числа.
// Владелец action queue резервирует ресурсы документа до вызова Begin.
type OpenDocuments struct {
	// mu защищает next и индексы; next — последний выделенный ID.
	mu   sync.Mutex
	next uint64
	// identities резервирует физические файлы, documents связывает готовые вкладки с ticket.
	identities map[source.FileIdentity]*OpenTicket
	documents  map[document.DocumentID]*OpenTicket
}

// OpenRequest задаёт Path (абсолютный либо относительно абсолютного BasePath)
// и ReadOnly, принудительно запрещающий правки независимо от прав файла.
type OpenRequest struct {
	Path, BasePath string
	ReadOnly       bool
}

// OpenTicket удерживает резервацию identity до Complete/Abort. owner — индекс,
// source — проверенное описание файла, readOnly — совмещённый запрет записи,
// browseOnly — разрешение завершённого префикса строки. document назначается
// Complete, done запрещает повторное завершение ticket. Дескрипторов здесь нет.
type OpenTicket struct {
	owner    *OpenDocuments
	source   source.FileSource
	readOnly bool
	// browseOnly разрешает показ завершённого prefix текущей дописываемой строки.
	browseOnly bool
	document   document.DocumentID
	done       bool
}

// OpenDecision содержит либо Existing (ID уже открытой вкладки), либо Ticket
// новой резервации. Для Ticket вызывающий завершает подготовку через Complete
// или Abort; ошибки не должны оставлять бесхозную резервацию.
type OpenDecision struct {
	Existing document.DocumentID
	Ticket   *OpenTicket
}

// NewOpenDocuments возвращает пустой индекс вкладок и FileIdentity.
// Результатом владеет вызывающий; файлов и worker процессов конструктор не открывает.
func NewOpenDocuments() *OpenDocuments {
	return &OpenDocuments{identities: map[source.FileIdentity]*OpenTicket{}, documents: map[document.DocumentID]*OpenTicket{}}
}

// Source возвращает значение проверенного FileSource, связанного с ticket.
// Данные описания копируются; вызов не открывает файловый дескриптор.
func (t *OpenTicket) Source() source.FileSource { return t.source }

// ReadOnly возвращает запрет правок, полученный из запроса и прав источника.
// Не проверяет права ОС повторно и не меняет документ.
func (t *OpenTicket) ReadOnly() bool { return t.readOnly }

// Begin инспектирует файл через ограниченный I/O worker. Совпадение FileIdentity
// активирует существующую вкладку, сохраняя её dirty/history/read-only состояние;
// одинаковая строка пути после внешней замены файла не считается совпадением.
// Begin принимает ctx отмены, заимствованный inspector ограниченного I/O и
// request с путём/базой/правом. Возвращает Existing либо новый owned Ticket,
// ошибку файловой проверки/отмены/переполнения либо Busy pending identity.
// Успешный Ticket caller обязан Complete/Abort; текстовый буфер здесь не создаётся.
func (o *OpenDocuments) Begin(ctx context.Context, inspector source.Inspector, request OpenRequest) (OpenDecision, error) {
	if o == nil || ctx == nil || inspector == nil {
		return OpenDecision{}, ErrInvalid
	}
	if err := ctx.Err(); err != nil {
		return OpenDecision{}, err
	}
	o.mu.Lock()
	if o.next == math.MaxUint64 {
		o.mu.Unlock()
		return OpenDecision{}, document.ErrOverflow
	}
	o.next++
	id := o.next
	o.mu.Unlock()
	file, err := source.OpenFileSource(ctx, inspector, id, request.Path, source.OpenOptions{BasePath: request.BasePath, Generation: 1})
	if err != nil {
		return OpenDecision{}, err
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if err = ctx.Err(); err != nil {
		return OpenDecision{}, err
	}
	if existing := o.identities[file.Version.Identity]; existing != nil {
		if !existing.done {
			return OpenDecision{}, document.ErrBusy
		}
		return OpenDecision{Existing: existing.document}, nil
	}
	ticket := &OpenTicket{owner: o, source: file, readOnly: request.ReadOnly || !file.Permissions.Writable}
	o.identities[file.Version.Identity] = ticket
	return OpenDecision{Ticket: ticket}, nil
}

// Complete вызывается только после готового Document и его защищённой базы либо
// SourceRoot Browse. Нельзя сообщать успех до завершения GUI/доменной подготовки.
// Complete принимает ненулевой id готового документа. Возвращает ErrInvalid
// для неверного ticket/id, ErrStale для уже завершённой резервации, ErrInvalid
// для занятого id, иначе nil и связывает ticket с опубликованной вкладкой.
func (t *OpenTicket) Complete(id document.DocumentID) error {
	if t == nil || t.owner == nil || id == 0 {
		return ErrInvalid
	}
	o := t.owner
	o.mu.Lock()
	defer o.mu.Unlock()
	if t.done || o.identities[t.source.Version.Identity] != t {
		return document.ErrStale
	}
	if o.documents[id] != nil {
		return document.ErrInvalid
	}
	t.document = id
	t.done = true
	o.documents[id] = t
	return nil
}

// Abort убирает только ещё не опубликованную резервацию. Освобождение файлов,
// worker leases и draft находится у владельца операции и требует отдельного Wait.
// Abort не принимает параметров и удаляет незавершённую резервацию identity.
// Возвращает ErrInvalid для неверного ticket, ErrStale после завершения либо nil.
// Физические owners и draft вызывающий освобождает отдельно.
func (t *OpenTicket) Abort() error {
	if t == nil || t.owner == nil {
		return ErrInvalid
	}
	o := t.owner
	o.mu.Lock()
	defer o.mu.Unlock()
	if t.done || o.identities[t.source.Version.Identity] != t {
		return document.ErrStale
	}
	delete(o.identities, t.source.Version.Identity)
	t.done = true
	return nil
}

// Forget вызывается после подтверждённого закрытия вкладки. Отмена close ничего
// не удаляет из индекса. FileIdentity не забывается при смене native проекции.
// Forget принимает id подтверждённо закрытого документа. Возвращает ErrInvalid
// для nil индекса/нулевого id, ErrStale для отсутствующей вкладки либо nil
// после удаления обеих связей. Файлов и самого Document не закрывает.
func (o *OpenDocuments) Forget(id document.DocumentID) error {
	if o == nil || id == 0 {
		return ErrInvalid
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	ticket := o.documents[id]
	if ticket == nil {
		return document.ErrStale
	}
	delete(o.documents, id)
	delete(o.identities, ticket.source.Version.Identity)
	return nil
}

// AllocateID резервирует новый ненулевой ID для буфера или привязки Save As.
// Возвращает уникальное значение в этом индексе либо ошибку переполнения.
func (o *OpenDocuments) AllocateID() (uint64, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.next == math.MaxUint64 {
		return 0, document.ErrOverflow
	}
	o.next++
	return o.next, nil
}

// RebindSource обновляет identity после собственного Save; file — проверенная
// версия опубликованного файла, id — существующий документ. Конфликт с другой
// вкладкой отклоняется без удаления прежней записи. Буфер без источника допускается.
// RebindSource принимает ненулевой id и проверенный file с ненулевым FileSource.ID.
// Возвращает ErrInvalid при неверной версии, ErrBusy если identity принадлежит
// другой вкладке, иначе nil после смены связи; прежний буфер и его право не меняет.
func (o *OpenDocuments) RebindSource(id document.DocumentID, file source.FileSource) error {
	if id == 0 || file.ID == 0 || file.Version.Validate() != nil {
		return ErrInvalid
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if other := o.identities[file.Version.Identity]; other != nil && other.document != id {
		return document.ErrBusy
	}
	ticket := o.documents[id]
	if ticket == nil {
		ticket = &OpenTicket{owner: o, document: id, done: true}
		o.documents[id] = ticket
	} else {
		delete(o.identities, ticket.source.Version.Identity)
	}
	ticket.source = file
	o.identities[file.Version.Identity] = ticket
	return nil
}

// DocumentForIdentity возвращает готовую вкладку физического файла identity.
// Нулевой результат означает отсутствие готовой связи; индекс и файл не меняются.
func (o *OpenDocuments) DocumentForIdentity(identity source.FileIdentity) document.DocumentID {
	if o == nil {
		return 0
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	if ticket := o.identities[identity]; ticket != nil && ticket.done {
		return ticket.document
	}
	return 0
}
