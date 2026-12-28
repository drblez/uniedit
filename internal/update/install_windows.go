package update

import (
	"crypto/rand"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

// createInstallerDir создаёт каталог с защищённой ACL текущего пользователя.
func createInstallerDir() (string, error) {
	temp, err := filepath.Abs(os.TempDir())
	if err != nil {
		return "", err
	}
	temp, err = filepath.EvalSymlinks(temp)
	if err != nil {
		return "", err
	}
	path := filepath.Join(temp, "uniedit-update-"+rand.Text())
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	sid := user.User.Sid.String()
	descriptor, err := windows.SecurityDescriptorFromString("O:" + sid + "D:P(A;OICI;FA;;;" + sid + ")")
	if err != nil {
		return "", err
	}
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	if err = windows.CreateDirectory(name, &attributes); err != nil {
		return "", err
	}
	runtime.KeepAlive(descriptor)
	return path, nil
}

// Start повторно сверяет файл под Windows handle, запрещающим запись и удаление
// до CreateProcess. Setup запускается напрямую с обычным мастером установки.
func (i *Installer) Start() error {
	name, err := windows.UTF16PtrFromString(i.path)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ, windows.FILE_SHARE_READ, nil,
		windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(handle), i.path)
	defer file.Close()
	var info windows.ByHandleFileInformation
	if err = windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&(windows.FILE_ATTRIBUTE_REPARSE_POINT|windows.FILE_ATTRIBUTE_DIRECTORY) != 0 {
		return errors.New("установщик заменён ссылкой или каталогом")
	}
	if err = i.candidate.verify(file, io.Discard); err != nil {
		return err
	}
	cmd := exec.Command(i.path)
	cmd.Dir = i.dir
	if err = cmd.Start(); err != nil {
		return err
	}
	_ = cmd.Process.Release()
	return nil
}

// NotifyLaunchFailure сообщает пользователю об ошибке запуска уже после выхода Qt.
func NotifyLaunchFailure() {
	text, _ := windows.UTF16PtrFromString("Не удалось запустить установщик. Откройте UniEdit и повторите обновление.")
	title, _ := windows.UTF16PtrFromString("Обновление UniEdit")
	_, _ = windows.MessageBox(0, text, title, windows.MB_ICONERROR)
}
