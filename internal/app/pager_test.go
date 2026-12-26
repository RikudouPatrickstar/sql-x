package app

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"sql-x/internal/cli"
	"sql-x/internal/db"
	"sql-x/internal/meta"
	"sql-x/internal/output"
	"sql-x/internal/pager"
)

func TestPagerEnabled(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name      string
		mode      pagerMode
		stdinTTY  bool
		stdoutTTY bool
		want      bool
	}{
		{name: "auto 终端启用", mode: pagerAuto, stdinTTY: true, stdoutTTY: true, want: true},
		{name: "on 终端启用", mode: pagerOn, stdinTTY: true, stdoutTTY: true, want: true},
		{name: "off 禁用", mode: pagerOff, stdinTTY: true, stdoutTTY: true, want: false},
		{name: "stdout 非终端禁用", mode: pagerAuto, stdinTTY: true, stdoutTTY: false, want: false},
		{name: "stdin 非终端禁用", mode: pagerOn, stdinTTY: false, stdoutTTY: true, want: false},
	}
	for _, tt := range cases {
		session := &interactiveSession{
			pagerMode: tt.mode,
			stdinTTY:  tt.stdinTTY,
			stdoutTTY: tt.stdoutTTY,
		}
		if got := session.pagerEnabled(); got != tt.want {
			t.Errorf("%s: pagerEnabled() = %v，期望 %v", tt.name, got, tt.want)
		}
	}
}

func TestMetaPagerCommand(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		line     string
		wantMode pagerMode
		wantOut  string
	}{
		{line: `\pager`, wantMode: pagerAuto, wantOut: "当前分页模式：auto"},
		{line: `\pager off`, wantMode: pagerOff, wantOut: "分页模式已切换为 off"},
		{line: `\pager ON`, wantMode: pagerOn, wantOut: "分页模式已切换为 on"},
		{line: `\pager auto`, wantMode: pagerAuto, wantOut: "分页模式已切换为 auto"},
	} {
		invocation, err := meta.Parse(tc.line)
		if err != nil {
			t.Fatalf("解析 %q 失败：%v", tc.line, err)
		}
		var stderr bytes.Buffer
		session := &interactiveSession{pagerMode: pagerAuto, stderr: &stderr}
		if err := session.metaPager(invocation); err != nil {
			t.Fatalf("执行 %q 失败：%v", tc.line, err)
		}
		if session.pagerMode != tc.wantMode {
			t.Errorf("%q 后模式 = %q，期望 %q", tc.line, session.pagerMode, tc.wantMode)
		}
		if !strings.Contains(stderr.String(), tc.wantOut) {
			t.Errorf("%q 输出 = %q，期望包含 %q", tc.line, stderr.String(), tc.wantOut)
		}
	}

	invocation, _ := meta.Parse(`\pager maybe`)
	var stderr bytes.Buffer
	session := &interactiveSession{pagerMode: pagerAuto, stderr: &stderr}
	if err := session.metaPager(invocation); err == nil || !strings.Contains(err.Error(), "未知的分页模式") {
		t.Fatalf("未知模式应报错，实际：%v", err)
	}
}

func TestNoPagerFlagSetsInitialModeOff(t *testing.T) {
	t.Parallel()

	got := runTest(t, []string{
		"-i", "--no-pager", "--driver", "sqlite", "--path", ":memory:",
	}, "\\pager\n", nil, nil)
	if got.code != ExitSuccess {
		t.Fatalf("退出码 = %d，期望 %d（stderr=%q）", got.code, ExitSuccess, got.stderr)
	}
	if got.stderr != "当前分页模式：off\n可选值：auto、on、off\n" {
		t.Fatalf("--no-pager 后默认分页模式应为 off：%q", got.stderr)
	}
}

func TestResultRowSourceAndPagerOutcomeSummary(t *testing.T) {
	t.Parallel()

	result := &db.Result{
		Columns: []string{"id", "name"},
		Rows: [][]db.Value{
			{db.TextValue("1"), db.TextValue("Alice")},
			{db.TextValue("2"), db.NullValue()},
		},
	}
	source := newResultRowSource(result)
	if got := strings.Join(source.Columns(), ","); got != "id,name" {
		t.Fatalf("Columns() = %q", got)
	}
	for i := 0; i < 2; i++ {
		row, ok, err := source.Next()
		if err != nil || !ok || len(row) != 2 {
			t.Fatalf("第 %d 次 Next() = (%v, %v, %v)", i, row, ok, err)
		}
	}
	if _, ok, err := source.Next(); err != nil || ok {
		t.Fatalf("读到末尾后 Next() = (%v, %v)", ok, err)
	}

	var stderr bytes.Buffer
	reportPagerOutcome(pager.Outcome{Loaded: 5, Completed: true}, &stderr)
	reportPagerOutcome(pager.Outcome{Loaded: 3}, &stderr)
	reportPagerOutcome(pager.Outcome{Loaded: 2, Error: errors.New("读取失败")}, &stderr)
	want := "返回 5 行\n已退出查看器，已读取 3 行（结果未全部读取）\n读取失败\n"
	if stderr.String() != want {
		t.Fatalf("分页摘要输出 = %q，期望 %q", stderr.String(), want)
	}
}

func TestExecutePagedStatementNonRowSetWithoutPager(t *testing.T) {
	t.Parallel()

	dir := t.TempDir()
	dbPath := dir + "/app.db"
	createDatabaseFile(t, dbPath)
	ctx := context.Background()
	opts, err := cli.Parse([]string{"--driver", "sqlite", "--path", dbPath, "--allow-write"})
	if err != nil {
		t.Fatalf("解析参数失败：%v", err)
	}
	conn, settings, err := openConnection(ctx, opts, nil, nil)
	if err != nil {
		t.Fatalf("打开 SQLite 失败：%v", err)
	}
	defer func() { _ = conn.Close() }()
	if _, err := conn.Execute(ctx, `CREATE TABLE items (id INTEGER PRIMARY KEY)`); err != nil {
		t.Fatalf("建表失败：%v", err)
	}
	plan, err := output.NewPlan("table", true, "", false, false)
	if err != nil {
		t.Fatalf("创建输出计划失败：%v", err)
	}
	var stdout, stderr bytes.Buffer
	session := &interactiveSession{
		conn:      conn,
		settings:  settings,
		plan:      plan,
		stdout:    &stdout,
		stderr:    &stderr,
		pagerMode: pagerAuto,
	}
	if err := session.executePagedStatement(ctx, `INSERT INTO items (id) VALUES (1), (2)`); err != nil {
		t.Fatalf("executePagedStatement 失败：%v", err)
	}
	if stdout.Len() != 0 || stderr.String() != "执行成功，影响 2 行\n" {
		t.Fatalf("无行集语句输出不符合预期：stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}
