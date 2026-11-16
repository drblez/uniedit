"""Ошибки матрицы реальных Windows кадров запрещают PASS GUI gate."""
import importlib.util
from pathlib import Path
import sys
import tempfile
import unittest
from unittest.mock import patch

SCRIPTS = Path(__file__).parents[1]
sys.path.insert(0, str(SCRIPTS))
SPEC = importlib.util.spec_from_file_location("windows_ci", SCRIPTS / "test-windows-ci.py")
CI = importlib.util.module_from_spec(SPEC)
SPEC.loader.exec_module(CI)


class WindowsOriginGateTests(unittest.TestCase):
    """Проверяет итоговый gate при одном неуспешном DPI/style профиле."""

    def test_origin_failure_blocks_typing_gate(self):
        """Win11/125 FAIL не скрывается успешным обычным typing и профилями Fusion."""
        profiles = []

        def run(name, command, env, reports):
            """Фиксирует профиль и имитирует один отказ экранной стабильности."""
            if name.startswith("qt-origin-"):
                profiles.append((env["UNIEDIT_TEST_QT_STYLE"], env["QT_SCALE_FACTOR"]))
            failure = name == "qt-origin-windows11-125"
            return {"id": name, "status": "FAIL" if failure else "PASS", "exit_code": int(failure)}

        with tempfile.TemporaryDirectory() as temporary, patch.object(CI, "_logged_check", side_effect=run):
            checks = CI._checks(Path(temporary), Path(temporary))
        gui = next(c for c in checks if c["id"] == "qt-typing")
        self.assertEqual(gui["status"], "FAIL")
        self.assertEqual(gui["exit_code"], 1)
        self.assertEqual(set(profiles), {(style, scale) for style in ["windows11", "Fusion"] for scale in ["1.0", "1.25", "1.5"]})

    def test_native_lua_failure_blocks_typing_gate(self):
        """Неверные клавиши/меню Lua запрещают installer при прочих PASS."""
        def run(name, command, env, reports):
            """Возвращает отказ только фактического native Lua gate."""
            failure = name == "qt-lua-native"
            return {"id": name, "status": "FAIL" if failure else "PASS", "exit_code": int(failure)}
        with tempfile.TemporaryDirectory() as temporary, patch.object(CI, "_logged_check", side_effect=run):
            checks = CI._checks(Path(temporary), Path(temporary))
        gui = next(c for c in checks if c["id"] == "qt-typing")
        self.assertEqual(gui["status"], "FAIL")
        self.assertEqual(gui["lua_native"]["status"], "FAIL")

    def test_native_settings_failure_blocks_typing_gate(self):
        """Успешный ввод не скрывает отказ параметров/клавиш нативных диалогов."""
        def run(name, command, env, reports):
            """Проверяет Windows surface и имитирует отказ диалоговой приёмки."""
            if name == "qt-settings-native":
                self.assertEqual(env["QT_QPA_PLATFORM"], "windows")
                self.assertNotIn("QT_STYLE_OVERRIDE", env)
            failure = name == "qt-settings-native"
            return {"id": name, "status": "FAIL" if failure else "PASS", "exit_code": int(failure)}
        with tempfile.TemporaryDirectory() as temporary, patch.object(CI, "_logged_check", side_effect=run):
            checks = CI._checks(Path(temporary), Path(temporary))
        gui = next(c for c in checks if c["id"] == "qt-typing")
        self.assertEqual(gui["status"], "FAIL")
        self.assertEqual(gui["settings_native"]["status"], "FAIL")

    def test_editor_failure_blocks_typing_gate(self):
        """Отказ шрифтов, меню языка или графического буфера запрещает выпуск."""
        for suite in ["interface_fonts", "language_menu", "buffer_dpi"]:
            with self.subTest(suite=suite):
                def run(name, command, env, reports):
                    """Запускает проверки редактора в настоящей среде Windows."""
                    if name.startswith("qt-") and name.endswith("-native"):
                        self.assertEqual(env["QT_QPA_PLATFORM"], "windows")
                    failure = name == "qt-" + suite + "-native"
                    return {"id": name, "status": "FAIL" if failure else "PASS", "exit_code": int(failure)}
                with tempfile.TemporaryDirectory() as temporary, patch.object(CI, "_logged_check", side_effect=run):
                    checks = CI._checks(Path(temporary), Path(temporary))
                gui = next(c for c in checks if c["id"] == "qt-typing")
                self.assertEqual(gui["status"], "FAIL")
                self.assertEqual(len(gui["editor_native"]), 3)


if __name__ == "__main__":
    unittest.main()
