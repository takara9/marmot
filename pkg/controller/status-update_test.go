package controller

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"testing"
)

func captureDefaultLogger(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	t.Cleanup(func() { slog.SetDefault(old) })
	return &buf
}

func TestLogStatusUpdateError_LogsFailureAndReturnsError(t *testing.T) {
	buf := captureDefaultLogger(t)
	want := errors.New("etcd unavailable")

	got := logStatusUpdateError("gateway", "gw-1", 7, want)

	if !errors.Is(got, want) {
		t.Fatalf("logStatusUpdateError() = %v, want %v", got, want)
	}
	for _, s := range []string{"level=ERROR", "resource=gateway", "id=gw-1", "status=7", "etcd unavailable"} {
		if !strings.Contains(buf.String(), s) {
			t.Fatalf("log output %q does not contain %q", buf.String(), s)
		}
	}
}

func TestLogStatusUpdateError_NoLogOnSuccess(t *testing.T) {
	buf := captureDefaultLogger(t)

	if err := logStatusUpdateError("gateway", "gw-1", 7, nil); err != nil {
		t.Fatalf("logStatusUpdateError() = %v, want nil", err)
	}
	if buf.Len() != 0 {
		t.Fatalf("unexpected log output: %q", buf.String())
	}
}
