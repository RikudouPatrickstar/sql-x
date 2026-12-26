package meta

import (
	"strings"
	"testing"
)

func TestParseCanonicalCommands(t *testing.T) {
	t.Parallel()

	cases := []struct {
		input      string
		name       string
		values     []string
		firstRaw   string
		wantErrSub string
	}{
		{input: `\help`, name: "help"},
		{input: `\HELP tables`, name: "help", values: []string{"tables"}, firstRaw: "tables"},
		{input: `\quit`, name: "quit"},
		{input: `\conninfo`, name: "conninfo"},
		{input: `\connections`, name: "connections"},
		{input: `\connect local-postgres`, name: "connect", values: []string{"local-postgres"}, firstRaw: "local-postgres"},
		{input: `\use "/tmp/my db.sqlite"`, name: "use", values: []string{"/tmp/my db.sqlite"}, firstRaw: `"/tmp/my db.sqlite"`},
		{input: `\use C:\data\app.db`, name: "use", values: []string{`C:\data\app.db`}, firstRaw: `C:\data\app.db`},
		{input: `\databases app*`, name: "databases", values: []string{"app*"}, firstRaw: "app*"},
		{input: `\schemas`, name: "schemas"},
		{input: `\tables app.user?`, name: "tables", values: []string{"app.user?"}, firstRaw: "app.user?"},
		{input: `\views`, name: "views"},
		{input: `\indexes`, name: "indexes"},
		{input: `\indexes main.users`, name: "indexes", values: []string{"main.users"}, firstRaw: "main.users"},
		{input: `\describe "MySchema"."My.Table"`, name: "describe", values: []string{"MySchema.My.Table"}, firstRaw: `"MySchema"."My.Table"`},
		{input: `\format json`, name: "format", values: []string{"json"}, firstRaw: "json"},
		{input: `\pager off`, name: "pager", values: []string{"off"}, firstRaw: "off"},
	}

	for _, tt := range cases {
		t.Run(tt.input, func(t *testing.T) {
			t.Parallel()
			invocation, err := Parse(tt.input)
			if err != nil {
				t.Fatalf("Parse() 返回错误：%v", err)
			}
			if invocation.Name != tt.name {
				t.Fatalf("命令名 = %q，期望 %q", invocation.Name, tt.name)
			}
			if len(invocation.Args) != len(tt.values) {
				t.Fatalf("参数个数 = %d，期望 %d：%#v", len(invocation.Args), len(tt.values), invocation.Args)
			}
			for i, want := range tt.values {
				if invocation.Args[i].Value != want {
					t.Errorf("第 %d 个参数 Value = %q，期望 %q", i, invocation.Args[i].Value, want)
				}
			}
			if len(tt.values) > 0 && invocation.Args[0].Raw != tt.firstRaw {
				t.Errorf("第一个参数 Raw = %q，期望 %q", invocation.Args[0].Raw, tt.firstRaw)
			}
		})
	}
}

func TestParseRejectsAliasesAndMalformedInput(t *testing.T) {
	t.Parallel()

	for _, input := range []string{`\q`, `\h`, `\?`, `\l`, `\dt`, `\d users`, `\c db`, `\unknown`} {
		_, err := Parse(input)
		if err == nil || !strings.Contains(err.Error(), "未知元命令") {
			t.Errorf("Parse(%q) 应报告未知元命令，实际：%v", input, err)
		}
	}
	if _, err := Parse(`\q`); err == nil || !strings.Contains(err.Error(), `\quit`) {
		t.Errorf(`\q 的未知提示应包含完整命令 \quit，实际：%v`, err)
	}

	for _, input := range []string{`\`, `\tables "unclosed`, `\connect 'unclosed`} {
		if _, err := Parse(input); err == nil {
			t.Errorf("Parse(%q) 应报错", input)
		}
	}
	if _, err := Parse(".quit"); err == nil {
		t.Error("点命令不应被解析为元命令")
	}
}

func TestHelpListsOnlyCanonicalCommands(t *testing.T) {
	t.Parallel()

	help := HelpText()
	for _, name := range []string{
		"help", "quit", "conninfo", "connections", "connect", "use",
		"databases", "schemas", "tables", "views", "indexes", "describe", "format", "pager",
	} {
		if !strings.Contains(help, `\`+name) {
			t.Errorf("全部帮助缺少命令 %q：%q", name, help)
		}
	}
	for _, legacy := range []string{`.quit`, `.exit`, `\q,`, `\dt,`} {
		if strings.Contains(help, legacy) {
			t.Errorf("全部帮助不应包含旧写法 %q：%q", legacy, help)
		}
	}

	topic, err := TopicHelp(`\TABLES`)
	if err != nil {
		t.Fatalf("TopicHelp() 返回错误：%v", err)
	}
	if !strings.Contains(topic, `\tables [schema.]模式`) || !strings.Contains(topic, "系统 schema") {
		t.Errorf("tables 主题帮助不符合预期：%q", topic)
	}
	if _, err := TopicHelp("q"); err == nil {
		t.Error("短命令名不应作为帮助别名")
	}
}

func TestLookupAndFormatUsage(t *testing.T) {
	t.Parallel()

	command, ok := Lookup("TABLES")
	if !ok || command.Name != "tables" {
		t.Fatalf("Lookup 应不区分大小写地找到 tables：%+v, %v", command, ok)
	}
	indexes, ok := Lookup("indexes")
	if !ok {
		t.Fatal("Lookup 应找到 indexes")
	}
	usage := FormatUsage(indexes)
	if !strings.Contains(usage, `\indexes 或 \indexes [schema.]表`) {
		t.Fatalf("FormatUsage 应使用“或”连接多个写法，实际：%q", usage)
	}
}

func TestPatternMatching(t *testing.T) {
	t.Parallel()

	pattern, err := ParsePattern("user*", true)
	if err != nil {
		t.Fatalf("ParsePattern() 返回错误：%v", err)
	}
	if !pattern.Match("USER_1") || pattern.Match("xuser") || pattern.Match("user_extra_2") == false {
		t.Error("未加引号的模式应不区分大小写并支持 * 通配符")
	}
	oneChar, _ := ParsePattern("user?", true)
	if !oneChar.Match("USER1") || oneChar.Match("user12") {
		t.Error("? 应只匹配一个字符")
	}

	quoted, err := ParsePattern(`"User*"`, true)
	if err != nil {
		t.Fatalf("ParsePattern() 返回错误：%v", err)
	}
	if !quoted.Match("User*") || quoted.Match("User1") || quoted.Match("user*") {
		t.Error("双引号内应精确匹配并把通配符当作字面字符")
	}

	exact, _ := ParsePattern("user*", false)
	if exact.Match("users") || !exact.Match("USER*") {
		t.Error("不允许通配符时 * 应按字面字符处理")
	}
}

func TestReferenceSplitsOnlyUnquotedDot(t *testing.T) {
	t.Parallel()

	reference, err := ParseReference(`"My.Schema"."My.Table"`, true)
	if err != nil {
		t.Fatalf("ParseReference() 返回错误：%v", err)
	}
	if reference.Schema == nil || !reference.Schema.Match("My.Schema") || reference.Schema.Match("my.schema") {
		t.Error("引号内的 schema 应保留原始大小写和点")
	}
	if !reference.Object.Match("My.Table") || reference.Object.Match("my.table") {
		t.Error("引号内的对象名应保留原始大小写和点")
	}

	reference, err = ParseReference("app.user*", true)
	if err != nil {
		t.Fatalf("ParseReference() 返回错误：%v", err)
	}
	if reference.Schema == nil || !reference.Schema.Match("APP") || !reference.Object.Match("USERS") {
		t.Error("未加引号的 schema 和对象模式都应不区分大小写")
	}

	if _, err := ParseReference(".users", true); err == nil {
		t.Error("缺少 schema 名时应报错")
	}
	if _, err := ParseReference("app.", true); err == nil {
		t.Error("缺少对象名时应报错")
	}
}
