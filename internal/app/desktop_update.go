package app

import (
	"context"

	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
	"git.drblez.ru/drblez/uniedit/internal/update"
)

// desktopUpdate передаёт завершённую проверку либо проверенный установщик.
type desktopUpdate struct {
	status    uint64
	candidate update.Candidate
	installer *update.Installer
}

// startUpdateCheck выполняет одну отменяемую проверку вне цикла GUI и файлового владельца.
func startUpdateCheck(ctx context.Context, version string) <-chan desktopUpdate {
	result := make(chan desktopUpdate, 1)
	go func() {
		var candidate update.Candidate
		err := Guard(0, Open, func() error {
			var err error
			candidate, err = update.Check(ctx, version)
			return err
		})
		switch {
		case err != nil:
			result <- desktopUpdate{status: qt.UpdateUnavailable}
		case candidate.Tag() != "":
			result <- desktopUpdate{status: qt.UpdateAvailable, candidate: candidate}
		default:
			result <- desktopUpdate{status: qt.UpdateCurrent}
		}
	}()
	return result
}

// startUpdateDownload скачивает один подтверждённый установщик вне цикла GUI.
func startUpdateDownload(ctx context.Context, candidate update.Candidate) <-chan desktopUpdate {
	result := make(chan desktopUpdate, 1)
	go func() {
		var installer *update.Installer
		err := Guard(0, Open, func() error {
			var err error
			installer, err = candidate.Download(ctx)
			return err
		})
		if err != nil {
			result <- desktopUpdate{status: qt.UpdateDownloadFailed}
			return
		}
		result <- desktopUpdate{installer: installer}
	}()
	return result
}
