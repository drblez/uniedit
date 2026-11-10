package platform

import (
	"context"
	"errors"

	"git.drblez.ru/drblez/uniedit/internal/source"
)

// ErrExportTargetConflict запрещает изменение подменённого temp/каталога или
// уже существующего назначения. Неизвестный исход публикации требует обследования.
var ErrExportTargetConflict = errors.New("не удалось подтвердить участников экспорта")

// ExportTargetEvidence закрепляет filesystem identities и подтверждённый вывод.
// Поля не содержат пользовательского текста; paths остаются в private manifest.
type ExportTargetEvidence struct {
	// Directory — каталог назначения; TransactionDirectory — собственный private каталог.
	Directory, TransactionDirectory source.FileIdentity
	// Temp — identity одного собственного файла, Bytes — длина подтверждённого префикса.
	Temp  source.FileIdentity
	Bytes uint64
	// SHA256 защищает весь подтверждённый вывод; Objects оставляет его нулём.
	SHA256 [32]byte
}

// NativeExportTarget принадлежит одному файловому worker. Методы выполняют каждый
// syscall через IOGate; Close освобождает handles, сохраняя данные для resume.
// Конструктор платформы OpenNativeExportTarget принимает destination, ненулевой
// exportID и nil expected для CreateNew. Resume сверяет expected identities;
// publication допускает уже удалённых участников публикации/явного отказа и
// восстановление отсутствующего lock-файла в проверенном private каталоге.
type NativeExportTarget interface {
	// Objects возвращает текущие identities/size после проверки private участников.
	// ctx задаёт I/O deadline; ошибка не разрешает усечение/удаление.
	Objects(ctx context.Context) (ExportTargetEvidence, error)
	// ReadAt читает data по неотрицательному offset; ctx ограничивает I/O.
	// Возвращает bytes/EOF/error, заимствует data до ответа, порция ≤256 КиБ.
	ReadAt(ctx context.Context, data []byte, offset int64) (int, error)
	// WriteAt пишет data≤256 КиБ по offset только в собственный незакрытый temp.
	// ctx задаёт отмену; возвращает bytes/error, данные заимствованы до ответа.
	WriteAt(ctx context.Context, data []byte, offset int64) (int, error)
	// Shrink уменьшает собственный temp до length bytes, рост запрещён.
	// ctx ограничивает проверку/усечение; ошибка не подтверждает новый размер.
	Shrink(ctx context.Context, length uint64) error
	// Sync закрепляет temp/имена участников в пределах ctx; возвращает ошибку барьера.
	Sync(ctx context.Context) error
	// CloseTemp закрывает writable handle до публикации, сохраняя OS lease.
	// ctx ограничивает Close; ошибка оставляет ownership до обследования/Wait.
	CloseTemp(ctx context.Context) error
	// Publish выполняет no-clobber после полной проверки evidence. Возвращает физический
	// исход и ошибку, ctx ограничивает I/O; неопределённый исход требует обследования.
	Publish(ctx context.Context, evidence ExportTargetEvidence) (SavePublication, error)
	// Published обследует identity/длину/полный SHA назначения. false,nil означает
	// доказанное отсутствие назначения и сохранный полный temp; ctx ограничивает
	// чтение, конфликт/ошибка не разрешают повтор Publish без решения.
	Published(ctx context.Context, evidence ExportTargetEvidence) (bool, error)
	// SyncPublished закрепляет проверенное назначение/каталог в пределах ctx;
	// возвращает ошибку durability, не заменяет обследование Published.
	SyncPublished(ctx context.Context) error
	// DiscardOwn удаляет проверенных участников evidence после Close, сохраняя
	// назначение. ctx задаёт deadline; ошибка сохраняет неподтверждённые остатки.
	DiscardOwn(ctx context.Context, evidence ExportTargetEvidence) error
	// Close закрывает handles в пределах ctx, не удаляет непроверенные файлы;
	// возвращает установленный исход Close, ошибка не означает физический Wait.
	Close(ctx context.Context) error
}
