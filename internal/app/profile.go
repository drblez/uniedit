package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/session"
	"git.drblez.ru/drblez/uniedit/internal/ui/qt"
)

// ErrShortcutConflict означает конфликт key с действием либо системной командой.
var ErrShortcutConflict = errors.New("сочетание клавиш занято действием или системой")

// profileKeys задаёт переносимые defaults проверяемых действий; native дополнительно
// сопоставляет platform QKeySequence и все QAction перед изменением shortcut.
var profileKeys = map[uint64]string{qt.NewAction: "Ctrl+N", qt.OpenAction: "Ctrl+O", qt.SaveAction: "Ctrl+S", qt.CommandAction: "F2", qt.UndoAction: "Ctrl+Z", qt.RedoAction: "Ctrl+Shift+Z", qt.SelectAllAction: "Ctrl+A", qt.CopyAction: "Ctrl+C", qt.CutAction: "Ctrl+X", qt.PasteAction: "Ctrl+V", qt.FindAction: "Ctrl+F", qt.FindNextAction: "F3", qt.ReplaceAction: "Ctrl+H", qt.GoToLineAction: "Ctrl+G"}

// ValidateProfile проверяет schema и эффективные keys до persistence/native apply.
// p не изменяется, результат — nil или фиксированная ошибка без пользовательских keys.
func ValidateProfile(p session.Profile) error {
	data, err := json.Marshal(p)
	if err != nil {
		return session.ErrProfile
	}
	if _, err = session.DecodeProfile(data); err != nil {
		return err
	}
	effective := map[uint64]string{}
	for id, key := range profileKeys {
		effective[id] = key
	}
	for id, key := range p.Shortcuts {
		if _, ok := profileKeys[id]; !ok {
			return session.ErrProfile
		}
		effective[id] = key
	}
	seen := map[string]bool{}
	for _, key := range effective {
		key = strings.ToLower(strings.ReplaceAll(key, " ", ""))
		if key == "" {
			continue
		}
		if seen[key] || key == "alt+f4" || key == "ctrl+alt+delete" || strings.Contains(key, "meta+") || strings.Contains(key, ",") {
			return ErrShortcutConflict
		}
		seen[key] = true
		parts := strings.Split(key, "+")
		last := parts[len(parts)-1]
		modifiers := map[string]bool{}
		for _, m := range parts[:len(parts)-1] {
			if modifiers[m] || (m != "ctrl" && m != "alt" && m != "shift") {
				return ErrShortcutConflict
			}
			modifiers[m] = true
		}
		function := false
		if strings.HasPrefix(last, "f") {
			n, e := strconv.Atoi(last[1:])
			function = e == nil && n >= 1 && n <= 35
		}
		ordinary := len(last) == 1 && ((last[0] >= 'a' && last[0] <= 'z') || (last[0] >= '0' && last[0] <= '9'))
		if !function && (!ordinary || !modifiers["ctrl"] && !modifiers["alt"]) {
			return ErrShortcutConflict
		}
	}
	return nil
}

// loadProfile открывает отдельный State manifest; ошибки настроек не запрещают
// открыть документ. Повреждённый файл сохраняется, новые настройки не записываются.
func (o *desktopOwner) loadProfile(ctx context.Context) error {
	file, err := o.state.OpenObject(ctx, platform.ObjectName{Kind: platform.ManifestObject, ID: 2, Generation: 1}, platform.OpenOrCreate)
	if err != nil {
		return err
	}
	o.profileFile = file
	journal, p, err := session.OpenProfileJournal(ctx, file)
	o.profileJournal = journal
	o.profileFailure = err
	if ValidateProfile(p) != nil {
		o.profileFailure = session.ErrProfile
		p = session.DefaultProfile("Classic")
	}
	return o.applyProfile(ctx, p, false)
}

// applyProfile сначала просит native проверить все platform keys, затем пишет
// durable настройку и применяет UI. Фаза проверки не меняет QObject/document state.
func (o *desktopOwner) applyProfile(ctx context.Context, p session.Profile, persist bool) error {
	if err := ValidateProfile(p); err != nil {
		return err
	}
	data, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if _, err = o.client.Call(ctx, qt.Request{Kind: qt.ProfileCommand, Arg0: 0}, data); err != nil {
		return err
	}
	if persist {
		if o.profileFailure != nil {
			return o.profileFailure
		}
		if err = o.profileJournal.Append(ctx, p); err != nil {
			o.profileFailure = err
			return err
		}
	}
	request := qt.Request{Kind: qt.ProfileCommand, Arg0: 1}
	if !persist {
		request.Arg1 = 1
	}
	if _, err = o.client.Call(ctx, request, data); err != nil {
		return err
	}
	o.profile = p
	o.lineGutter = p.Panels.Lines
	for _, r := range o.records {
		r.gutterGeneration = 0
		if err = o.publishGutterRows(ctx, r); err != nil {
			return err
		}
	}
	return nil
}

// desktopPanelState — внутреннее задание записи запомненных значений панелей в профиль.
const desktopPanelState uint64 = 1<<63 | 9

// savePanelState записывает состояние панелей (JSON native) в журнал профиля.
// Native уже применил эти значения, поэтому повторно профиль в GUI не передаётся.
// При неисправном журнале значения остаются только в памяти сеанса: отказ записи
// профиля уже сохранён в profileFailure и не должен останавливать работу с панелями.
func (o *desktopOwner) savePanelState(ctx context.Context, data []byte) error {
	var dialogs map[string]map[string]any
	if err := json.Unmarshal(data, &dialogs); err != nil {
		return session.ErrProfile
	}
	p := o.profile
	p.Schema, p.Dialogs = 2, dialogs
	return o.saveAppliedProfile(ctx, p)
}

// saveAppliedProfile сохраняет уже применённые настройки без повторной раскладки
// окна. При повреждённом журнале обновляет только память, сохраняя файл для проверки.
func (o *desktopOwner) saveAppliedProfile(ctx context.Context, p session.Profile) error {
	if err := ValidateProfile(p); err != nil {
		return err
	}
	o.profile = p
	if o.profileFailure != nil || o.profileJournal == nil {
		return nil
	}
	if err := o.profileJournal.Append(ctx, p); err != nil {
		o.profileFailure = err
		return err
	}
	return nil
}

// profileAction использует обычный неблокирующий prompt, сохраняя dirty/history.
func (o *desktopOwner) profileAction(ctx context.Context) error {
	if err := o.stateDirectory(ctx); err != nil {
		return err
	}
	data, err := json.Marshal(o.profile)
	if err != nil {
		return err
	}
	choice, text, err := o.prompt(ctx, nil, 11, string(data))
	if err != nil || choice == 0 {
		return err
	}
	p, err := session.DecodeProfile([]byte(text))
	if err != nil {
		return err
	}
	// Старая схема панели не передавала Dialogs. Новая передаёт свежий native
	// снимок, включая размер только что подтверждённой панели; queued PanelState
	// ещё не обязан прийти Go actor и не должен теряться при apply.
	if p.Schema == 1 {
		p.Dialogs = o.profile.Dialogs
	}
	p.Schema = 2
	if err = o.applyProfile(ctx, p, true); err != nil {
		if errors.Is(err, ErrShortcutConflict) || qt.IsStatus(err, qt.Invalid) {
			return fmt.Errorf("%w: прежняя конфигурация сохранена", ErrShortcutConflict)
		}
	}
	return err
}
