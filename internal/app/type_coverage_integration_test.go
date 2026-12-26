package app

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// 类型覆盖测试使用的固定查询。
const typeCoverageQuery = "SELECT * FROM sqlx_type_matrix ORDER BY id"

// 各数据库测试数据中的通用标记值，用于验证端到端输出。
const (
	typeCoverageUnicode = "张三 😀 O'Reilly"
	typeCoverageEscaped = "line1\nline2\ttab|pipe\\slash"
	typeCoverageBinary  = "0x00ff10deadbeef"
	typeCoverageMinInt  = "-9223372036854775808"
)

// typeCoverageTarget 保存一个待测试数据库的连接信息。
type typeCoverageTarget struct {
	name        string
	driver      string
	host        string
	port        int
	user        string
	password    string
	database    string
	tlsMode     string
	sqlitePath  string
	envPrefix   string
	defaultPort int
}

// discoverTypeCoverageTargets 根据 SQL_X_TEST_* 环境变量发现已就绪的目标数据库。
func discoverTypeCoverageTargets() []typeCoverageTarget {
	var targets []typeCoverageTarget
	if path := os.Getenv("SQL_X_TEST_SQLITE_PATH"); path != "" {
		targets = append(targets, typeCoverageTarget{name: "sqlite", driver: "sqlite", sqlitePath: path})
	}

	network := []typeCoverageTarget{
		{name: "postgres", driver: "postgres", envPrefix: "SQL_X_TEST_POSTGRES", defaultPort: 5432},
		{name: "mysql", driver: "mysql", envPrefix: "SQL_X_TEST_MYSQL", defaultPort: 3306},
		{name: "mariadb", driver: "mariadb", envPrefix: "SQL_X_TEST_MARIADB", defaultPort: 3306},
		{name: "sqlserver", driver: "sqlserver", envPrefix: "SQL_X_TEST_SQLSERVER", defaultPort: 1433},
		{name: "oracle", driver: "oracle", envPrefix: "SQL_X_TEST_ORACLE", defaultPort: 1521},
	}
	for _, target := range network {
		host := os.Getenv(target.envPrefix + "_HOST")
		if host == "" {
			continue
		}
		target.host = host
		target.port = target.defaultPort
		if raw := os.Getenv(target.envPrefix + "_PORT"); raw != "" {
			if parsed, err := strconv.Atoi(raw); err == nil {
				target.port = parsed
			}
		}
		target.user = os.Getenv(target.envPrefix + "_USER")
		target.password = os.Getenv(target.envPrefix + "_PASSWORD")
		target.database = os.Getenv(target.envPrefix + "_DATABASE")
		target.tlsMode = os.Getenv(target.envPrefix + "_TLS_MODE")
		if target.tlsMode == "" {
			target.tlsMode = "disable"
		}
		targets = append(targets, target)
	}
	return targets
}

// writeTypeCoverageConfig 为指定目标生成临时 sql-x 配置文件。
func writeTypeCoverageConfig(t *testing.T, target typeCoverageTarget) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sql-x.yaml")
	var content string
	if target.driver == "sqlite" {
		content = fmt.Sprintf("default_connection: target\nconnections:\n  target:\n    driver: sqlite\n    path: %q\n", target.sqlitePath)
	} else {
		content = fmt.Sprintf(`default_connection: target
connections:
  target:
    driver: %s
    host: %s
    port: %d
    user: %s
    password: %q
    database: %s
    connect_timeout: 20s
    tls:
      mode: %s
`, target.driver, target.host, target.port, target.user, target.password, target.database, target.tlsMode)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("写入临时配置失败：%v", err)
	}
	return path
}

// runTypeCoverageCLI 通过 app.Run 执行一次命令行调用。
func runTypeCoverageCLI(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	return runTypeCoverageCLIWithInput(t, "", args...)
}

// runTypeCoverageCLIWithInput 通过 app.Run 执行一次带标准输入的调用。
func runTypeCoverageCLIWithInput(t *testing.T, stdin string, args ...string) (int, string, string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	code := Run(ctx, args, strings.NewReader(stdin), &stdout, &stderr, "test")
	return code, stdout.String(), stderr.String()
}

// TestTypeCoverage 验证各输出格式能从真实数据库完整输出类型覆盖表。
func TestTypeCoverage(t *testing.T) {
	targets := discoverTypeCoverageTargets()
	if len(targets) == 0 {
		t.Skip("未设置 SQL_X_TEST_* 环境变量，跳过类型覆盖端到端测试")
	}

	for _, target := range targets {
		t.Run(target.name, func(t *testing.T) {
			configPath := writeTypeCoverageConfig(t, target)

			// JSON 数组输出。
			t.Run("json", func(t *testing.T) {
				code, stdout, stderr := runTypeCoverageCLI(t,
					"--config", configPath, "-e", typeCoverageQuery, "--format", "json")
				requireTypeCoverageSuccess(t, code, stderr)
				var rows []map[string]any
				if err := json.Unmarshal([]byte(stdout), &rows); err != nil {
					t.Fatalf("JSON 输出无法解析：%v\n%s", err, stdout)
				}
				if len(rows) != 3 {
					t.Fatalf("JSON 行数 = %d，期望 3", len(rows))
				}
				row1 := jsonRowAsStrings(t, rows[0])
				requireJSONContains(t, row1, typeCoverageUnicode, "row1 unicode")
				requireJSONContains(t, row1, typeCoverageEscaped, "row1 escaped text")
				requireJSONContains(t, row1, typeCoverageBinary, "row1 binary")
				requireJSONContains(t, row1, "1", "row1 id")
				if row1["id"] != "1" {
					t.Errorf("row1 id = %#v，期望 \"1\"", row1["id"])
				}
				for column, value := range rows[1] {
					if strings.EqualFold(column, "id") {
						if value != "2" {
							t.Errorf("row2 id = %#v，期望 \"2\"", value)
						}
						continue
					}
					if value != nil {
						t.Errorf("row2 列 %s = %#v，期望 null", column, value)
					}
				}
				row3 := jsonRowAsStrings(t, rows[2])
				requireJSONContains(t, row3, typeCoverageMinInt, "row3 min bigint")
				if row3["id"] != "3" {
					t.Errorf("row3 id = %#v，期望 \"3\"", row3["id"])
				}
			})

			// JSONL 输出。
			t.Run("jsonl", func(t *testing.T) {
				code, stdout, stderr := runTypeCoverageCLI(t,
					"--config", configPath, "-e", typeCoverageQuery, "--format", "jsonl")
				requireTypeCoverageSuccess(t, code, stderr)
				lines := strings.Split(strings.TrimSuffix(stdout, "\n"), "\n")
				if len(lines) != 3 {
					t.Fatalf("JSONL 行数 = %d，期望 3", len(lines))
				}
				for i, line := range lines {
					var row map[string]any
					if err := json.Unmarshal([]byte(line), &row); err != nil {
						t.Fatalf("JSONL 第 %d 行无法解析：%v\n%s", i+1, err, line)
					}
				}
				first := jsonRowAsStrings(t, mustUnmarshalJSONObject(t, lines[0]))
				requireJSONContains(t, first, typeCoverageUnicode, "jsonl unicode")
				requireJSONContains(t, first, typeCoverageBinary, "jsonl binary")
				last := jsonRowAsStrings(t, mustUnmarshalJSONObject(t, lines[2]))
				requireJSONContains(t, last, typeCoverageMinInt, "jsonl min bigint")
			})

			// CSV 输出。
			t.Run("csv", func(t *testing.T) {
				code, stdout, stderr := runTypeCoverageCLI(t,
					"--config", configPath, "-e", typeCoverageQuery, "--format", "csv")
				requireTypeCoverageSuccess(t, code, stderr)
				records := parseDelimitedOutput(t, stdout, ',')
				requireTabularCoverage(t, "csv", records)
			})

			// TSV 输出。
			t.Run("tsv", func(t *testing.T) {
				code, stdout, stderr := runTypeCoverageCLI(t,
					"--config", configPath, "-e", typeCoverageQuery, "--format", "tsv")
				requireTypeCoverageSuccess(t, code, stderr)
				records := parseDelimitedOutput(t, stdout, '\t')
				requireTabularCoverage(t, "tsv", records)
			})

			// table 输出。
			t.Run("table", func(t *testing.T) {
				code, stdout, stderr := runTypeCoverageCLI(t,
					"--config", configPath, "-e", typeCoverageQuery, "--format", "table")
				requireTypeCoverageSuccess(t, code, stderr)
				requireVisibleOutputMarkers(t, stdout)
			})

			// markdown 输出。
			t.Run("markdown", func(t *testing.T) {
				code, stdout, stderr := runTypeCoverageCLI(t,
					"--config", configPath, "-e", typeCoverageQuery, "--format", "markdown")
				requireTypeCoverageSuccess(t, code, stderr)
				if !strings.Contains(strings.ToUpper(stdout), "| ID |") {
					t.Errorf("markdown 输出缺少表头：\n%s", stdout)
				}
				requireVisibleOutputMarkers(t, stdout)
			})

			// 交互模式下的连接信息，支持独立 schema 的驱动应显示对应原生称呼。
			t.Run("conninfo", func(t *testing.T) {
				code, stdout, stderr := runTypeCoverageCLIWithInput(t,
					"\\conninfo\n\\quit\n", "--config", configPath, "-i")
				if code != ExitSuccess {
					t.Fatalf("交互模式退出码 = %d，期望 %d，stderr=%s", code, ExitSuccess, stderr)
				}
				if stdout != "" {
					t.Errorf("conninfo 不应写 stdout：%q", stdout)
				}
				for _, want := range []string{"连接名：target", "驱动：" + target.driver} {
					if !strings.Contains(stderr, want) {
						t.Errorf("conninfo 缺少 %q：%q", want, stderr)
					}
				}
				schemaLabel := map[string]string{
					"postgres":  "模式",
					"sqlserver": "架构",
					"oracle":    "方案",
				}[target.name]
				currentSchema := ""
				if schemaLabel != "" {
					prefix := schemaLabel + "："
					for _, line := range strings.Split(stderr, "\n") {
						if strings.HasPrefix(line, prefix) {
							currentSchema = strings.TrimPrefix(line, prefix)
						}
					}
					if currentSchema == "" {
						t.Errorf("conninfo 应显示当前%s：%q", schemaLabel, stderr)
					}
				}
				if schemaLabel == "" {
					for _, label := range []string{"模式：", "架构：", "方案：", "schema："} {
						if strings.Contains(stderr, label) {
							t.Errorf("conninfo 不应显示 %s：%q", label, stderr)
						}
					}
				}
			})

			// 默认只读拦截写操作。
			t.Run("write-guard", func(t *testing.T) {
				updateSQL := "UPDATE sqlx_type_matrix SET id = id WHERE id = 999"
				code, stdout, stderr := runTypeCoverageCLI(t,
					"--config", configPath, "-e", updateSQL)
				if code != ExitFailure {
					t.Fatalf("只读模式退出码 = %d，期望 %d", code, ExitFailure)
				}
				if stdout != "" {
					t.Errorf("只读拦截不应输出 stdout：%q", stdout)
				}
				if !strings.Contains(stderr, "--allow-write") {
					t.Errorf("只读拦截错误信息未提示 --allow-write：%q", stderr)
				}
			})

			// 显式允许写操作并校验受影响行数输出。
			t.Run("allow-write", func(t *testing.T) {
				updateSQL := "UPDATE sqlx_type_matrix SET id = id WHERE id = 999"
				code, stdout, stderr := runTypeCoverageCLI(t,
					"--config", configPath, "--allow-write", "-e", updateSQL)
				if code != ExitSuccess {
					t.Fatalf("写操作退出码 = %d，期望 %d，stderr=%s", code, ExitSuccess, stderr)
				}
				if stdout != "" {
					t.Errorf("0 行更新不应输出 stdout：%q", stdout)
				}
				if !strings.Contains(stderr, "影响 0 行") {
					t.Errorf("stderr 未报告受影响 0 行：%q", stderr)
				}
			})
		})
	}
}

func requireTypeCoverageSuccess(t *testing.T, code int, stderr string) {
	t.Helper()
	if code != ExitSuccess {
		t.Fatalf("退出码 = %d，期望 %d，stderr=%s", code, ExitSuccess, stderr)
	}
	if !strings.Contains(stderr, "返回 3 行") {
		t.Fatalf("stderr 未报告返回 3 行：%q", stderr)
	}
}

func jsonRowAsStrings(t *testing.T, row map[string]any) map[string]string {
	t.Helper()
	result := make(map[string]string, len(row))
	for key, value := range row {
		if value == nil {
			continue
		}
		text, ok := value.(string)
		if !ok {
			t.Fatalf("JSON 列 %s 的值类型为 %T，期望 string 或 null", key, value)
		}
		result[strings.ToLower(key)] = text
	}
	return result
}

func requireJSONContains(t *testing.T, row map[string]string, want, label string) {
	t.Helper()
	for _, value := range row {
		if value == want {
			return
		}
	}
	t.Errorf("%s：未在行中找到值 %q", label, want)
}

func mustUnmarshalJSONObject(t *testing.T, line string) map[string]any {
	t.Helper()
	var row map[string]any
	if err := json.Unmarshal([]byte(line), &row); err != nil {
		t.Fatalf("JSON 对象无法解析：%v\n%s", err, line)
	}
	return row
}

func parseDelimitedOutput(t *testing.T, stdout string, comma rune) [][]string {
	t.Helper()
	reader := csv.NewReader(strings.NewReader(stdout))
	reader.Comma = comma
	records, err := reader.ReadAll()
	if err != nil {
		t.Fatalf("解析分隔符输出失败：%v\n%s", err, stdout)
	}
	return records
}

func requireTabularCoverage(t *testing.T, label string, records [][]string) {
	t.Helper()
	if len(records) != 4 {
		t.Fatalf("%s 记录数 = %d，期望 4（表头 + 3 行）", label, len(records))
	}
	columnCount := len(records[0])
	for i, record := range records {
		if len(record) != columnCount {
			t.Fatalf("%s 第 %d 行字段数 = %d，期望 %d", label, i, len(record), columnCount)
		}
	}
	if !strings.EqualFold(records[0][0], "id") {
		t.Errorf("%s 表头第一列 = %q，期望 id", label, records[0][0])
	}
	row1 := strings.Join(records[1], "\x00")
	for _, want := range []string{typeCoverageUnicode, typeCoverageEscaped, typeCoverageBinary} {
		if !strings.Contains(row1, want) {
			t.Errorf("%s 第一行缺少 %q", label, want)
		}
	}
	if records[2][0] != "2" {
		t.Errorf("%s 第二行 id = %q，期望 2", label, records[2][0])
	}
	for _, field := range records[2][1:] {
		if field != "" {
			t.Errorf("%s NULL 行存在非空字段：%q", label, field)
		}
	}
	row3 := strings.Join(records[3], "\x00")
	if !strings.Contains(row3, typeCoverageMinInt) {
		t.Errorf("%s 第三行缺少 64 位最小值 %q", label, typeCoverageMinInt)
	}
}

func requireVisibleOutputMarkers(t *testing.T, stdout string) {
	t.Helper()
	for _, want := range []string{typeCoverageUnicode, "NULL", "<7 bytes>", typeCoverageMinInt} {
		if !strings.Contains(stdout, want) {
			t.Errorf("输出缺少 %q", want)
		}
	}
}
