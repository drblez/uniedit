//go:build integration

package qtprobe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/app"
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// TestDesktop3270RussianTypeface проверяет реальный Go/Qt/worker маршрут:
// встроенный face содержит 66 русских букв без fallback, Latin/Cyrillic имеют
// одну ширину, Full/Windowed/Browse получают оформленный кадр без правки файла.
// Необязательные PNG сохраняют только собственное окно на синтетическом тексте.
func TestDesktop3270RussianTypeface(t *testing.T) {
	for _, mode := range []document.Mode{document.EditFull, document.EditWindowed, document.Browse} {
		t.Run(string(mode), func(t *testing.T) {
			base := localDesktopDir(t)
			path := filepath.Join(base, "пример.json")
			tail := "Русский текст: АБВГДЕЁЖЗИЙКЛМНОПРСТУФХЦЧШЩЪЫЬЭЮЯ / абвгдеёжзийклмнопрстуфхцчшщъыьэюя"
			if mode == document.EditWindowed {
				tail += strings.Repeat("данные ", 220000)
			}
			text := "{\n  \"приложение\": \"UNIEDIT / 3270\",\n  \"статус\": \"Готово к работе\",\n  \"действия\": [\"Открыть\", \"Найти\", \"Изменить\", \"Сохранить\"],\n  \"счётчик\": 3270,\n  \"готов\": true,\n  \"русский\": \"Съешь ещё этих мягких французских булок, да выпей чаю.\",\n  \"данные\": \"" + tail + "\"\n}\n"
			if err := os.WriteFile(path, []byte(text), 0600); err != nil {
				t.Fatal(err)
			}
			options := app.DesktopOptions{BasePath: base, StatePath: filepath.Join(base, "state"), Startup: app.StartupOptions{Paths: []string{path}, Browse: mode == document.Browse}}
			if mode == document.EditWindowed {
				options.MaxWorkingBytes = 96 << 20
			}
			h := startDesktop(t, options)
			opened := "Opened"
			if mode == document.Browse {
				opened = "BrowseOpened"
			}
			events := h.waitKinds(opened, "Styled")
			if e := events[opened]; e.Mode != mode {
				t.Fatal("не тот режим", e)
			}
			destination := ""
			if directory := os.Getenv("UNIEDIT_THEME_SCREENSHOT_DIR"); directory != "" {
				if !filepath.IsAbs(directory) {
					t.Fatal("нужен абсолютный synthetic screenshot directory")
				}
				if err := os.MkdirAll(directory, 0700); err != nil {
					t.Fatal(err)
				}
				destination = filepath.Join(directory, "3270-"+string(mode)+".png")
			}
			// Go публикует Styled до очередного status ACK; даём GUI отрисовать итоговую metadata.
			time.Sleep(100 * time.Millisecond)
			if !themeSnapshot(destination) {
				t.Fatal("не принята GUI проверка шрифта")
			}
			for end := time.Now().Add(4 * time.Second); ; {
				status := themeSnapshotStatus()
				if status == 1 {
					break
				}
				if status < 0 || time.Now().After(end) {
					t.Fatal("не подтверждён IBM 3270 / кириллица / моноширинность / кадр", status)
				}
				time.Sleep(10 * time.Millisecond)
			}
			// Исследовательское действие после оформления не создаёт текстовой правки.
			h.action(qt.SelectAllAction, "Action")
			raw, err := os.ReadFile(path)
			if err != nil || string(raw) != text {
				t.Fatal("оформление изменило источник", err)
			}
			h.stop()
		})
	}
}
