package osm

import (
	"errors"
	"os"
	"testing"
)

type luaWriteCloser struct {
	writeErr error
	closeErr error
	closes   int
}

func (f *luaWriteCloser) Write(p []byte) (int, error) {
	if f.writeErr != nil {
		return 0, f.writeErr
	}
	return len(p), nil
}

func (f *luaWriteCloser) Close() error {
	f.closes++
	return f.closeErr
}

func TestWritePipelineLuaScriptClosesFailedWrite(t *testing.T) {
	for _, tc := range []struct {
		name               string
		writeErr, closeErr error
		wantError          string
	}{
		{name: "write failure", writeErr: errors.New("write failed"), wantError: "write failed"},
		{name: "write failure wins over close failure", writeErr: errors.New("write failed"), closeErr: errors.New("close failed"), wantError: "write failed"},
		{name: "close failure", closeErr: errors.New("close failed"), wantError: "close failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &luaWriteCloser{writeErr: tc.writeErr, closeErr: tc.closeErr}
			r := &capturingReporter{}
			if writePipelineLuaScript(f, "area", r) {
				t.Fatal("failed file accepted")
			}
			if f.closes != 1 {
				t.Errorf("Close calls=%d, want 1", f.closes)
			}
			if !r.failed || r.code != "osm.import.lua_write_failed" || r.params["region_id"] != "area" || r.params["error"] != tc.wantError {
				t.Errorf("unexpected failure: %+v", r)
			}
			if r.message != "Lua-Script konnte nicht geschrieben werden: "+tc.wantError {
				t.Errorf("message=%q", r.message)
			}
		})
	}
}

func TestWritePipelineLuaScriptClosesCompletedScript(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "script-*.lua")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = f.Close() })
	r := &capturingReporter{}
	if !writePipelineLuaScript(f, "area", r) || r.failed {
		t.Fatalf("script failed: %+v", r)
	}
	if _, err := f.Write([]byte("extra")); !errors.Is(err, os.ErrClosed) {
		t.Fatalf("script left open: %v", err)
	}
	data, err := os.ReadFile(f.Name())
	if err != nil || string(data) != string(LuaScript) {
		t.Fatalf("script content mismatch: %v", err)
	}
}
