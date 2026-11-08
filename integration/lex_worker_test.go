//go:build integration

package integration_test

import (
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"git.drblez.ru/drblez/uniedit/internal/highlight"
	"git.drblez.ru/drblez/uniedit/internal/platform"
	"git.drblez.ru/drblez/uniedit/internal/worker"
)

type remoteStyleVerifier struct{ files map[uint64]*worker.RemoteFile }

func (v remoteStyleVerifier) Verify(ctx context.Context, ref highlight.ArtifactRef) error {
	file := v.files[ref.ID]
	if file == nil {
		return highlight.ErrInvalid
	}
	size, err := file.Size(ctx)
	if err != nil {
		return err
	}
	if size != ref.Bytes {
		return highlight.ErrInvalid
	}
	hash := sha256.New()
	buffer := make([]byte, 64<<10)
	for offset := uint64(0); offset < size; {
		count := min(uint64(len(buffer)), size-offset)
		n, err := file.ReadAt(ctx, buffer[:count], int64(offset))
		if err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		if uint64(n) != count {
			return io.ErrUnexpectedEOF
		}
		_, _ = hash.Write(buffer[:n])
		offset += uint64(n)
	}
	var actual [32]byte
	copy(actual[:], hash.Sum(nil))
	if actual != ref.SHA256 {
		return highlight.ErrInvalid
	}
	return nil
}
func TestLexillaRunsInRealBulkWorkerAndSealsDurableCache(t *testing.T) {
	executable := os.Getenv("UNIEDIT_TEST_WORKER")
	if !filepath.IsAbs(executable) {
		t.Fatal("нужен абсолютный UNIEDIT_TEST_WORKER")
	}
	pool, err := worker.NewPool(executable, worker.DefaultIOPolicy())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		pool.Stop()
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := pool.Wait(ctx); err != nil {
			t.Error(err)
		}
	})
	parent, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ctx := worker.WithOperationID(parent, 1)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	resources := []worker.ResourceKey{{Generation: 1}}
	state, err := pool.OpenStateRoot(ctx, filepath.Join(base, "profile"), resources)
	if err != nil {
		t.Fatal(err)
	}
	name := platform.ObjectName{Kind: platform.CacheObject, ID: 100, Generation: 1}
	prepared, err := state.OpenObject(ctx, name, platform.CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	text := []byte("<?xml version=\"1.0\"?>\r\n<r a=\"я😀\"><![CDATA[x<y]]><x/></r>\r\n")
	if _, err = prepared.WriteAt(ctx, text, 0); err != nil {
		t.Fatal(err)
	}
	if err = prepared.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if err = prepared.Close(ctx); err != nil {
		t.Fatal(err)
	}
	bulk, err := pool.OpenRootForRole(ctx, worker.BulkRole, filepath.Join(base, "profile"), resources)
	if err != nil {
		t.Fatal(err)
	}
	var files [5]*worker.RemoteFile
	files[0], err = bulk.OpenObject(ctx, name, platform.ReadOnly)
	if err != nil {
		t.Fatal(err)
	}
	for index := 1; index < len(files); index++ {
		files[index], err = bulk.OpenObject(ctx, platform.ObjectName{Kind: platform.CacheObject, ID: uint64(100 + index), Generation: 2}, platform.CreateNew)
		if err != nil {
			t.Fatal(err)
		}
	}
	key, err := highlight.RootKey(7, 1, highlight.XML)
	if err != nil {
		t.Fatal(err)
	}
	ctx = worker.WithOperationID(parent, 2)
	request := highlight.BaselineRequest{OperationID: 2, GenerationID: 2, Key: key, SourceBytes: uint64(len(text)), PageBytes: 17, CacheBytes: 256 << 10}
	wrong := sha256.Sum256(text)
	wrong[0] ^= 1
	if _, err = pool.RunLexBaseline(ctx, 8, request, wrong, files); err == nil {
		t.Fatal("чужой source hash принят")
	} else {
		var remote *worker.RemoteError
		if !errors.As(err, &remote) || remote.Code != "StaleSource" {
			t.Fatal(err)
		}
	}
	if size, err := files[1].Size(ctx); err != nil || size != 0 {
		t.Fatal("отклонённый source получил styles", size, err)
	}
	failedGeneration, err := highlight.NewGeneration(1, key)
	if err != nil {
		t.Fatal(err)
	}
	if err = failedGeneration.Disable(highlight.StaleSource); err != nil {
		t.Fatal(err)
	}
	if _, err = failedGeneration.ReadyFor(key); !errors.Is(err, highlight.ErrNotReady) || failedGeneration.Snapshot().StatusText() == "" {
		t.Fatal("ошибка baseline не стала видимым Disabled", err)
	}
	ctx = worker.WithOperationID(parent, 3)
	request.OperationID = 3
	reply, err := pool.RunLexBaseline(ctx, 8, request, sha256.Sum256(text), files)
	if err != nil {
		t.Fatal(err)
	}
	if reply.Result.Lines != 3 || reply.Result.PeakCacheBytes > 256<<10 {
		t.Fatal(reply.Result)
	}
	if _, err = files[1].WriteAt(ctx, []byte{99}, 0); err == nil {
		t.Fatal("parent изменил запечатанный style cache")
	}
	ctx = worker.WithOperationID(parent, 4)
	verified, err := highlight.VerifyManifest(ctx, reply.Manifest, remoteStyleVerifier{map[uint64]*worker.RemoteFile{101: files[1], 103: files[3], 104: files[4]}})
	if err != nil {
		t.Fatal(err)
	}
	generation, err := highlight.NewGeneration(2, key)
	if err != nil {
		t.Fatal(err)
	}
	if err = generation.Publish(verified); err != nil {
		t.Fatal(err)
	}
	if _, err = generation.ReadyFor(key); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(text))
	if _, err = files[0].ReadAt(ctx, got, 0); err != nil {
		t.Fatal(err)
	}
	if string(got) != string(text) {
		t.Fatal("lexer изменил source cache")
	}
	for _, file := range files {
		if err = file.Close(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err = bulk.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if err = state.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
