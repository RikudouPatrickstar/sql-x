package cli

import (
	"strings"
	"testing"
)

func TestParseNoPager(t *testing.T) {
	t.Parallel()

	opts, err := Parse([]string{"-i", "--no-pager"})
	if err != nil {
		t.Fatalf("Parse() 返回错误：%v", err)
	}
	if !opts.NoPager {
		t.Fatal("--no-pager 应设置 NoPager")
	}
	def, err := Parse([]string{"-i"})
	if err != nil {
		t.Fatalf("Parse() 返回错误：%v", err)
	}
	if def.NoPager {
		t.Fatal("未传 --no-pager 时 NoPager 应为 false")
	}
	if !strings.Contains(HelpText(), "--no-pager") || !strings.Contains(HelpText(), "\\pager") {
		t.Fatal("帮助文本应说明 --no-pager 和 \\pager")
	}
}
