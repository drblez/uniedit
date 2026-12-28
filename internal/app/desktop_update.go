package app

import (
	"context"

	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/update"
)

// desktopUpdate несёт только статус проверки и проверенный тег выпуска.
type desktopUpdate struct {
	status uint64
	tag    string
}

// startUpdateCheck выполняет одну отменяемую проверку вне цикла GUI и файлового владельца.
func startUpdateCheck(ctx context.Context, version string) <-chan desktopUpdate {
	result := make(chan desktopUpdate, 1)
	go func() {
		var tag string
		err := Guard(0, Open, func() error {
			var err error
			tag, err = update.Check(ctx, version)
			return err
		})
		switch {
		case err != nil:
			result <- desktopUpdate{status: qt.UpdateUnavailable}
		case tag != "":
			result <- desktopUpdate{status: qt.UpdateAvailable, tag: tag}
		default:
			result <- desktopUpdate{status: qt.UpdateCurrent}
		}
	}()
	return result
}
