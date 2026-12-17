package objstore

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"testing"
)

func TestInject(t *testing.T) {
	ctx := t.Context()
	s := NewInject(NewMemory())
	put := func(key string) error {
		_, err := s.Put(ctx, key, bytes.NewReader([]byte("data")), PutOptions{})
		return err
	}
	if err := put("a"); err != nil {
		t.Fatal(err)
	}
	injected := errors.New("injected")
	var seen []string
	s.SetHook(func(op Op, key string) error {
		seen = append(seen, op.String()+" "+key)
		switch key {
		case "fail":
			return injected
		case "lost":
			return fmt.Errorf("%w: %w", injected, ErrLostReply)
		}
		return nil
	})

	// A failed request does not reach the store.
	if err := put("fail"); !errors.Is(err, injected) {
		t.Errorf("Put = %v, want the injected error", err)
	}
	// A request whose reply is lost does.
	if err := put("lost"); !errors.Is(err, injected) {
		t.Errorf("Put = %v, want the injected error", err)
	}
	if _, err := s.Head(ctx, "fail"); !errors.Is(err, injected) {
		t.Errorf("Head = %v, want the injected error", err)
	}
	if _, _, err := s.Get(ctx, "fail"); !errors.Is(err, injected) {
		t.Errorf("Get = %v, want the injected error", err)
	}
	if _, err := s.GetRange(ctx, "fail", 0, 1); !errors.Is(err, injected) {
		t.Errorf("GetRange = %v, want the injected error", err)
	}
	if err := s.Delete(ctx, "fail"); !errors.Is(err, injected) {
		t.Errorf("Delete = %v, want the injected error", err)
	}
	for _, err := range s.List(ctx, "fail") {
		if !errors.Is(err, injected) {
			t.Errorf("List = %v, want the injected error", err)
		}
	}
	rc, err := s.GetRange(ctx, "a", 1, 2)
	if err != nil {
		t.Fatal(err)
	}
	got, _ := io.ReadAll(rc)
	rc.Close()
	if string(got) != "at" {
		t.Errorf("GetRange = %q", got)
	}
	if len(seen) != 8 || seen[0] != "put fail" || seen[7] != "get-range a" {
		t.Errorf("the hook saw %q", seen)
	}

	s.SetHook(nil)
	if _, err := s.Head(ctx, "fail"); !errors.Is(err, ErrNotFound) {
		t.Errorf("the failed Put stored the object: %v", err)
	}
	if _, err := s.Head(ctx, "lost"); err != nil {
		t.Errorf("the Put with the lost reply did not store the object: %v", err)
	}
	if n := s.Count(OpPut); n != 2 {
		t.Errorf("%d puts reached the store, want 2", n)
	}
	if n := s.Count(OpHead); n != 2 {
		t.Errorf("%d heads reached the store, want 2", n)
	}
}
