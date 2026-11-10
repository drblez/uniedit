//go:build linux || darwin

package platform

import (
	"context"
	"errors"
	"testing"
)

// TestShrinkCacheCapabilityAndGate проверяет запрет усечения durable/source
// объектов, readonly/sealed cache и роста, а также отказ до Ftruncate.
func TestShrinkCacheCapabilityAndGate(t *testing.T) {
	dir, gate, _ := stateTestRoot(t)
	ctx := t.Context()
	file, err := dir.OpenObject(ctx, ObjectName{Kind: CacheObject, ID: 881, Generation: 1}, CreateNew)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close(ctx)
	if _, err = file.WriteAt(ctx, []byte("abcdef"), 0); err != nil {
		t.Fatal(err)
	}
	service := NewIOService(ServicePolicy{})
	handle, err := service.keep(serviceObject{file: file, name: ObjectName{Kind: CacheObject, ID: 881, Generation: 1}, mode: CreateNew})
	if err != nil {
		t.Fatal(err)
	}
	original := service.objects[handle]
	for _, object := range []serviceObject{
		{file: file, name: ObjectName{Kind: BaseObject}, mode: ReadWrite},
		{file: file, name: ObjectName{Kind: AddObject}, mode: ReadWrite},
		{file: file, name: ObjectName{Kind: ManifestObject}, mode: ReadWrite},
		{file: file, name: ObjectName{Kind: TemporaryObject}, mode: ReadWrite},
		{file: file, name: original.name, mode: ReadOnly},
		{file: file, name: original.name, mode: ReadWrite, sealed: true},
	} {
		service.objects[handle] = object
		before := len(gate.calls)
		if _, err = service.Execute(ctx, gate, ServiceRequest{Command: ShrinkCacheCommand, Handle: handle, Offset: 3}); !errors.Is(err, ErrPermissions) || len(gate.calls) != before {
			t.Fatal(object.name.Kind, err)
		}
	}
	service.objects[handle] = original
	gate.deny = ShrinkCall
	if _, err = service.Execute(ctx, gate, ServiceRequest{Command: ShrinkCacheCommand, Handle: handle, Offset: 3}); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	gate.deny = ""
	if size, err := file.Size(ctx); err != nil || size != 6 {
		t.Fatal(size, err)
	}
	if _, err = service.Execute(ctx, gate, ServiceRequest{Command: ShrinkCacheCommand, Handle: handle, Offset: 3}); err != nil {
		t.Fatal(err)
	}
	if size, err := file.Size(ctx); err != nil || size != 3 {
		t.Fatal(size, err)
	}
	before := len(gate.calls)
	if _, err = service.Execute(ctx, gate, ServiceRequest{Command: ShrinkCacheCommand, Handle: handle, Offset: 4}); !errors.Is(err, ErrInvalid) {
		t.Fatal(err)
	}
	for _, call := range gate.calls[before:] {
		if call.Kind == ShrinkCall {
			t.Fatal("рост дошёл до syscall")
		}
	}
}
