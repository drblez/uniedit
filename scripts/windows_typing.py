"""Проверка ввода установленного exe через Windows SendInput, без тестовых API."""

from __future__ import annotations

import ctypes
from contextlib import ExitStack
from ctypes import wintypes as w
import json
import os
from pathlib import Path
import subprocess
import shutil
import tempfile
import time


class _WindowsInput:
    """Управляет только окном запущенного тестом процесса на Windows runner."""

    def __init__(self, pid: int):
        """Связывает драйвер с pid; HWND других процессов не выбираются."""
        self.pid = pid
        self.user = ctypes.WinDLL("user32", use_last_error=True)
        self.kernel = ctypes.WinDLL("kernel32", use_last_error=True)
        pointer = ctypes.c_size_t

        class Mouse(ctypes.Structure):
            """Layout Win32 MOUSEINPUT нужен только для правильного размера union."""
            _fields_ = [("dx", w.LONG), ("dy", w.LONG), ("data", w.DWORD),
                        ("flags", w.DWORD), ("time", w.DWORD), ("extra", pointer)]

        class Keyboard(ctypes.Structure):
            """Layout Win32 KEYBDINPUT; extra имеет разрядность указателя."""
            _fields_ = [("vk", w.WORD), ("scan", w.WORD), ("flags", w.DWORD),
                        ("time", w.DWORD), ("extra", pointer)]

        class Payload(ctypes.Union):
            """Union INPUT с естественным выравниванием Win64."""
            _fields_ = [("keyboard", Keyboard), ("mouse", Mouse)]

        class Input(ctypes.Structure):
            """Layout Win32 INPUT; type=1 означает keyboard."""
            _fields_ = [("kind", w.DWORD), ("payload", Payload)]

        self.input_type = Input
        self.keyboard_type = Keyboard
        self.callback_type = ctypes.WINFUNCTYPE(w.BOOL, w.HWND, w.LPARAM)
        self.user.EnumWindows.argtypes = [self.callback_type, w.LPARAM]
        self.user.GetWindowThreadProcessId.argtypes = [w.HWND, ctypes.POINTER(w.DWORD)]
        self.user.IsWindowVisible.argtypes = [w.HWND]
        self.user.GetWindow.argtypes = [w.HWND, w.UINT]
        self.user.GetWindow.restype = w.HWND
        self.user.SetForegroundWindow.argtypes = [w.HWND]
        self.user.GetForegroundWindow.restype = w.HWND
        self.user.SendInput.argtypes = [w.UINT, ctypes.POINTER(Input), ctypes.c_int]
        self.user.OpenClipboard.argtypes = [w.HWND]
        self.user.GetClipboardData.argtypes = [w.UINT]
        self.user.GetClipboardData.restype = w.HANDLE
        self.kernel.GlobalLock.argtypes = [w.HANDLE]
        self.kernel.GlobalLock.restype = ctypes.c_void_p
        self.kernel.GlobalUnlock.argtypes = [w.HANDLE]
        self.user.PostMessageW.argtypes = [w.HWND, w.UINT, w.WPARAM, w.LPARAM]
        self.user.SendMessageW.argtypes = [w.HWND, w.UINT, w.WPARAM, w.LPARAM]
        self.user.SendMessageW.restype = w.LPARAM
        self.user.LoadKeyboardLayoutW.argtypes = [w.LPCWSTR, w.UINT]
        self.user.LoadKeyboardLayoutW.restype = w.HANDLE
        self.user.GetKeyboardLayout.argtypes = [w.DWORD]
        self.user.GetKeyboardLayout.restype = w.HANDLE
        self.user.VkKeyScanExW.argtypes = [w.WCHAR, w.HANDLE]
        self.user.VkKeyScanExW.restype = w.SHORT
        self.window = 0
        self.prior_layout = None
        self.clipboard_length = None
        self.foreground_owned = None

    def find(self) -> int:
        """Возвращает видимое главное HWND данного pid либо 0 до его создания."""
        found = []

        @self.callback_type
        def visit(hwnd, _):
            """Собирает только собственные видимые окна без owner HWND."""
            pid = w.DWORD()
            self.user.GetWindowThreadProcessId(hwnd, ctypes.byref(pid))
            if pid.value == self.pid and self.user.IsWindowVisible(hwnd) and not self.user.GetWindow(hwnd, 4):
                found.append(hwnd)
            return True

        self.user.EnumWindows(visit, 0)
        return found[0] if found else 0

    def focus(self) -> None:
        """Требует реальный foreground собственного окна; без него тест не PASS."""
        self.user.SetForegroundWindow(self.window)
        if self.user.GetForegroundWindow() != self.window:
            raise ValueError("Windows не предоставила foreground тестовому редактору")

    def key(self, vk: int = 0, scan: int = 0, flags: int = 0) -> None:
        """Отправляет один Win32 keyboard INPUT; отказ не заменяется direct API."""
        event = self.input_type()
        event.kind = 1
        event.payload.keyboard = self.keyboard_type(vk, scan, flags, 0, 0)
        if self.user.SendInput(1, ctypes.byref(event), ctypes.sizeof(event)) != 1:
            raise OSError("Windows SendInput отклонён")

    def press(self, vk: int, control: bool = False) -> None:
        """Доставляет клавишу или Ctrl-сочетание с обязательным отпусканием Ctrl."""
        if control:
            self.key(0x11)
        try:
            self.key(vk)
            self.key(vk, flags=2)
        finally:
            if control:
                self.key(0x11, flags=2)

    def text(self, value: str) -> None:
        """Доставляет UTF-16 через VK_PACKET, включая русские символы."""
        encoded = value.encode("utf-16-le")
        for offset in range(0, len(encoded), 2):
            unit = int.from_bytes(encoded[offset:offset+2], "little")
            self.key(scan=unit, flags=4)
            self.key(scan=unit, flags=6)

    def russian_layout(self) -> int:
        """Включает RU только у своего окна и подтверждает layout его GUI thread."""
        thread = self.user.GetWindowThreadProcessId(self.window, None)
        self.prior_layout = self.user.GetKeyboardLayout(thread)
        layout = self.user.LoadKeyboardLayoutW("00000419", 0x80)
        if not layout:
            raise OSError("Windows не загрузила русскую раскладку")
        self.user.SendMessageW(self.window, 0x50, 0, layout)
        if (self.user.GetKeyboardLayout(thread) or 0) & 0xFFFF != 0x0419:
            raise ValueError("Раскладка окна не переключилась на русский язык")
        return layout

    def layout_character(self, value: str, layout: int) -> None:
        """Доставляет реальную virtual key и Shift по VkKeyScanExW данного HKL."""
        key = self.user.VkKeyScanExW(value, layout)
        if key < 0 or (key >> 8) & 6:
            raise ValueError("Контрольный символ не представлен обычной клавишей RU")
        shift = bool((key >> 8) & 1)
        if shift:
            self.key(0x10)
        try:
            self.press(key & 0xFF)
        finally:
            if shift:
                self.key(0x10, flags=2)

    def restore_layout(self) -> None:
        """Возвращает прежнюю раскладку своего окна после проверки."""
        if self.prior_layout:
            self.user.SendMessageW(self.window, 0x50, 0, self.prior_layout)

    def copied(self, expected: str, timeout: float = 5) -> bool:
        """Проверяет настоящий Ctrl+A/C и CF_UNICODETEXT, не читая модель Go."""
        deadline = time.monotonic() + timeout
        while time.monotonic() < deadline:
            self.foreground_owned = self.user.GetForegroundWindow() == self.window
            if self.user.OpenClipboard(None):
                try:
                    self.user.EmptyClipboard()
                finally:
                    self.user.CloseClipboard()
                break
            time.sleep(.01)
        self.press(0x41, True)
        self.press(0x43, True)
        while time.monotonic() < deadline:
            self.foreground_owned = self.user.GetForegroundWindow() == self.window
            if self.user.OpenClipboard(None):
                try:
                    handle = self.user.GetClipboardData(13)
                    address = self.kernel.GlobalLock(handle) if handle else None
                    if address:
                        try:
                            actual = ctypes.wstring_at(address)
                            self.clipboard_length = len(actual)
                            if actual == expected:
                                return True
                        finally:
                            self.kernel.GlobalUnlock(handle)
                finally:
                    self.user.CloseClipboard()
            time.sleep(.01)
        return False


def _cleanup_process(process: subprocess.Popen, base: Path, reports: Path) -> None:
    """Останавливает только свой process tree и сохраняет логи до удаления профиля."""
    if process.poll() is None:
        subprocess.run(["taskkill", "/PID", str(process.pid), "/T", "/F"], capture_output=True, timeout=20)
        process.wait(timeout=20)
    for log in (base / "profile").rglob("*.log"):
        target = reports / "application-logs" / log.relative_to(base / "profile")
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(log, target)


def _wait_saved(path: Path, expected: bytes) -> None:
    """Ожидает доступность и точное содержимое файла после Ctrl+S."""
    deadline = time.monotonic() + 10
    while time.monotonic() < deadline:
        try:
            if path.read_bytes() == expected:
                return
        except PermissionError:
            # WindowsSaveBackend.Publish использует ReplaceFileW; во время замены
            # чтение контрольного файла может завершиться отказом доступа.
            pass
        time.sleep(.02)
    raise ValueError("Ctrl+S не сохранил весь введённый текст")


def check_typing(binary: Path, reports: Path) -> bool:
    """Запускает поставочный exe и проверяет paced русский ввод/Backspace/Undo/Save.

    Args:
        binary: Каталог установленного приложения и его runtime.
        reports: Каталог фактического отчёта и синтетических логов приложения.
    Returns:
        True только после точного совпадения clipboard, сохранённого файла и
        штатного выхода. Физическая клавиатура и конкретный IME ОС не проверяются.
    """
    reports.mkdir(parents=True, exist_ok=True)
    report = {"status": "FAIL", "scope": "installed-windows-input", "delivery": "SendInput/VK_PACKET+RU virtual keys",
              "physical_keyboard": "NOT_RUN", "os_ime": "NOT_RUN"}
    process = None
    driver = None
    try:
        if os.name != "nt" or "WINEPREFIX" in os.environ:
            raise ValueError("Нужен нативный Windows desktop")
        with tempfile.TemporaryDirectory(prefix="uniedit-input-") as temporary, ExitStack() as cleanup:
            base = Path(temporary)
            path = base / "проверка ввода.txt"
            path.write_text("ready", encoding="utf-8")
            env = os.environ.copy()
            system = Path(env.get("SystemRoot", r"C:\Windows"))
            env.update(LOCALAPPDATA=str(base / "profile"), QT_QPA_PLATFORM="windows",
                       PATH=os.pathsep.join(map(str, [binary, system / "System32", system])))
            for key in ["QT_PLUGIN_PATH", "QT_QPA_PLATFORM_PLUGIN_PATH", "QT_IM_MODULE"]:
                env.pop(key, None)
            process = subprocess.Popen([str(binary / "uniedit.exe"), str(path)], cwd=base, env=env)
            cleanup.callback(_cleanup_process, process, base, reports)
            driver = _WindowsInput(process.pid)
            deadline = time.monotonic() + 30
            while time.monotonic() < deadline and process.poll() is None:
                driver.window = driver.find()
                if driver.window:
                    driver.focus()
                    if driver.copied("ready", 1):
                        break
                time.sleep(.05)
            else:
                raise ValueError("Поставочный редактор не открыл контрольный документ")
            driver.press(8)  # Удалить выделенный startup oracle.
            value = "ТекстabcЯю" * 10
            started = time.monotonic()
            for index, character in enumerate(value):
                time.sleep(max(0, started + index * .05 - time.monotonic()))
                driver.text(character)
            if not driver.copied(value):
                raise ValueError("Непрерывный ввод потерял/изменил символы")
            report.update(unicode_input="PASS", unicode_characters=len(value))
            driver.press(8)
            layout = driver.russian_layout()
            value = "ТекстёЯюаб" * 10
            started = time.monotonic()
            for index, character in enumerate(value):
                time.sleep(max(0, started + index * .05 - time.monotonic()))
                driver.layout_character(character, layout)
            if not driver.copied(value):
                raise ValueError("Ввод/Ctrl+A/C в русской раскладке изменил текст")
            report.update(russian_input="PASS", russian_layout="00000419/PASS", layout_characters=len(value))
            driver.press(0x27)  # Снять Ctrl+A и поставить caret в конец.
            driver.press(8)
            if not driver.copied(value[:-1]):
                raise ValueError("Backspace изменил неверный диапазон")
            driver.press(0x5A, True)
            if not driver.copied(value):
                raise ValueError("Undo не восстановил текст")
            driver.press(0x53, True)
            _wait_saved(path, value.encode("utf-8"))
            driver.restore_layout()
            driver.user.PostMessageW(driver.window, 0x10, 0, 0)
            if process.wait(timeout=20) != 0:
                raise ValueError("Поставочный редактор завершился с ошибкой")
            report.update(status="PASS", characters=200, interval_ms=50, russian_layout="00000419/PASS",
                          clipboard="PASS", backspace="PASS", undo="PASS", save="PASS", exit="PASS")
    except (OSError, ValueError, subprocess.SubprocessError) as exc:
        report["reason"] = str(exc)
        if driver is not None:
            report["clipboard_length"] = driver.clipboard_length
            report["foreground_owned"] = driver.foreground_owned
    finally:
        if process is not None and process.poll() is None:
            subprocess.run(["taskkill", "/PID", str(process.pid), "/T", "/F"], capture_output=True, timeout=20)
        (reports / "typing.json").write_text(json.dumps(report, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")
    print(json.dumps(report, ensure_ascii=False), flush=True)
    return report["status"] == "PASS"
