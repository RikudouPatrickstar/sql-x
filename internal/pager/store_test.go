package pager

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRowStoreSpillsToDiskAndCleansUp(t *testing.T) {
	t.Parallel()

	store := newRowStore(3)
	rows := make([][]string, 0, 10)
	for i := 0; i < 10; i++ {
		row := []string{"行-" + string(rune('a'+i)), "值"}
		rows = append(rows, row)
		if err := store.Append(row); err != nil {
			t.Fatalf("追加第 %d 行失败：%v", i, err)
		}
	}
	if store.Len() != 10 {
		t.Fatalf("Len() = %d，期望 10", store.Len())
	}
	if !store.spilled || store.tempDir == "" {
		t.Fatal("超过内存上限后应写入临时文件")
	}
	tempDir := store.tempDir
	for i, want := range rows {
		got := store.Get(i)
		if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
			t.Fatalf("第 %d 行 = %q，期望 %q", i, got, want)
		}
	}
	if got := store.Get(-1); got != nil {
		t.Fatalf("越界读取应返回 nil：%q", got)
	}
	if got := store.Get(10); got != nil {
		t.Fatalf("越界读取应返回 nil：%q", got)
	}
	store.Close()
	if _, err := os.Stat(filepath.Clean(tempDir)); !os.IsNotExist(err) {
		t.Fatalf("Close 后应删除临时目录 %s，err=%v", tempDir, err)
	}
	if store.Len() != 0 {
		t.Fatalf("Close 后 Len() = %d，期望 0", store.Len())
	}
}
