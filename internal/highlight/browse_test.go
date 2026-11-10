package highlight

import (
	"git.drblez.ru/drblez/uniedit/internal/document"
	"git.drblez.ru/drblez/uniedit/internal/source"
	"testing"
)

// TestBrowsePeakDependsOnResourcesNotDocumentLimit проверяет codec upper bound,
// естественное переполнение и неполный EOF; 1/4 ГиБ не объявляются недопустимыми.
func TestBrowsePeakDependsOnResourcesNotDocumentLimit(t *testing.T) {
	for _, size := range []uint64{100, 1 << 30, 4 << 30, 1 << 40} {
		for _, encoding := range []document.Encoding{document.UTF8, document.UTF16LE, document.CP1251} {
			format := document.Format{Encoding: encoding, InsertionEOL: document.LF, BOM: encoding == document.UTF16LE}
			s := BrowseSnapshot{Version: source.SourceVersion{Generation: 1, Identity: source.FileIdentity{System: "Linux", FileLow: 1}, Size: size}, Format: format}
			upper, err := s.UTF8Upper()
			if err != nil || upper < size-2 {
				t.Fatal(size, encoding, upper, err)
			}
			s.ReadableBytes = document.Count{Known: true, Value: 1}
			if _, err = s.UTF8Upper(); err != ErrNotReady {
				t.Fatal(err)
			}
		}
	}
}
