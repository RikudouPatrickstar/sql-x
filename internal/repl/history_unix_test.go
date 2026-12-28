//go:build !windows

package repl

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func openHistoryReader(t *testing.T, historyPath string) *readlineReader {
	t.Helper()
	session := NewSession(Config{
		Stdin:       strings.NewReader(""),
		Stderr:      io.Discard,
		UseReadline: true,
		HistoryFile: historyPath,
	})
	reader, err := session.defaultReader()
	if err != nil {
		t.Fatalf("初始化 readline 失败：%v", err)
	}
	instance, ok := reader.(*readlineReader)
	if !ok {
		t.Fatalf("defaultReader 应返回 readlineReader，实际 %T", reader)
	}
	return instance
}

func requireFileMode(t *testing.T, path string, want os.FileMode) {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("读取历史文件 %s 失败：%v", path, err)
	}
	if got := info.Mode().Perm(); got != want {
		t.Fatalf("历史文件权限 = %04o，期望 %04o", got, want)
	}
}

func TestHistoryFileNewPermissions(t *testing.T) {
	oldUmask := syscall.Umask(0o022)
	defer syscall.Umask(oldUmask)

	path := filepath.Join(t.TempDir(), ".sql-x_history")
	reader := openHistoryReader(t, path)
	defer func() { _ = reader.Close() }()
	requireFileMode(t, path, 0o600)
}

func TestHistoryFileExistingPermissionsTightened(t *testing.T) {
	oldUmask := syscall.Umask(0o022)
	defer syscall.Umask(oldUmask)

	path := filepath.Join(t.TempDir(), ".sql-x_history")
	if err := os.WriteFile(path, []byte("SELECT 1\n"), 0o644); err != nil {
		t.Fatalf("写入历史文件失败：%v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("设置宽松权限失败：%v", err)
	}
	reader := openHistoryReader(t, path)
	defer func() { _ = reader.Close() }()
	requireFileMode(t, path, 0o600)
}

func TestHistoryFilePermissionsAfterRewrite(t *testing.T) {
	oldUmask := syscall.Umask(0o022)
	defer syscall.Umask(oldUmask)

	path := filepath.Join(t.TempDir(), ".sql-x_history")
	var content strings.Builder
	for i := 0; i < 520; i++ {
		content.WriteString("SELECT ")
		content.WriteString(strings.Repeat("x", i%10))
		content.WriteString(";\n")
	}
	if err := os.WriteFile(path, []byte(content.String()), 0o644); err != nil {
		t.Fatalf("写入超限历史文件失败：%v", err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatalf("设置宽松权限失败：%v", err)
	}
	reader := openHistoryReader(t, path)
	defer func() { _ = reader.Close() }()
	requireFileMode(t, path, 0o600)
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatalf("重写后的临时文件应已改名，stat err=%v", err)
	}
}

func TestHistoryFileErrorsDoNotBlockReader(t *testing.T) {
	missingParent := filepath.Join(t.TempDir(), "missing", ".sql-x_history")
	reader := openHistoryReader(t, missingParent)
	defer func() { _ = reader.Close() }()
}
