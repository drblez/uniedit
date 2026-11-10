"""Контракты упаковки: хеши, отсутствие silent overwrite и platform entrypoints."""
import importlib.util
from pathlib import Path
import sys
import tempfile
import unittest
ROOT=Path(__file__).resolve().parents[2]
sys.path.insert(0,str(ROOT/'scripts'))
spec=importlib.util.spec_from_file_location('uniedit_package',ROOT/'scripts/package.py')
package=importlib.util.module_from_spec(spec)
spec.loader.exec_module(package)


class PackageTests(unittest.TestCase):
    """Проверки состава независимы от наличия native Windows/macOS SDK."""
    def test_manifest_covers_both_binaries_and_runtime(self):
        """Полный состав различает helper/runtime и выявляет замену файла."""
        with tempfile.TemporaryDirectory() as temporary:
            root=Path(temporary)
            for name in ['bin/uniedit','bin/uniedit-worker','qt/lib/Qt6Core','licenses/Qt.txt']:
                target=root/name
                target.parent.mkdir(parents=True,exist_ok=True)
                target.write_bytes(name.encode())
            inventory=package.inventory(root)
            self.assertEqual(len(inventory),4)
            (root/'bin/uniedit-worker').write_bytes(b'changed')
            self.assertNotEqual(inventory,package.inventory(root))

    def test_different_runtime_of_same_name_is_rejected(self):
        """Коллизия patched и системной библиотеки не скрывается копированием."""
        with tempfile.TemporaryDirectory() as temporary:
            root=Path(temporary)
            (root/'source').write_bytes(b'patched')
            (root/'target').write_bytes(b'old')
            with self.assertRaises(ValueError): package.copy_file(root/'source',root/'target')
            self.assertEqual((root/'target').read_bytes(),b'old')

    def test_native_entrypoints_forward_arguments_without_eval(self):
        """Все платформы используют один валидатор SDK и не интерполируют CLI в код."""
        for name in ['linux/package.sh','macos/package.sh','windows/package.ps1']:
            text=(ROOT/'packaging'/name).read_text()
            self.assertIn('scripts/package.py',text)
            self.assertNotIn('eval ',text)
        self.assertIn('"$@"',(ROOT/'packaging/linux/package.sh').read_text())
        self.assertIn('@args',(ROOT/'packaging/windows/package.ps1').read_text())
