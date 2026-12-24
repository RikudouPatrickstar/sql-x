package db

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"

	"sql-x/internal/sqlscan"
)

// postgresByteaOID 是 PostgreSQL 中 bytea 类型的 OID。
const postgresByteaOID = 17

// postgresConnection 通过 pgconn 的简单查询协议执行 SQL。该协议直接把服务端
// 文本表示返回给调用方，适合不做参数绑定的导出场景。
type postgresConnection struct {
	conn *pgconn.PgConn
}

func openPostgres(ctx context.Context, cfg Config) (Connection, error) {
	pgConfig, err := postgresConnConfig(cfg)
	if err != nil {
		return nil, err
	}
	conn, err := pgconn.ConnectConfig(ctx, pgConfig)
	if err != nil {
		return nil, err
	}
	return &postgresConnection{conn: conn}, nil
}

// postgresConnConfig 把 sql-x 的连接设置转换为 pgconn.Config。配置通过标准
// URL 形式交给 pgconn 解析，以便复用其 sslmode、sslrootcert 和多主机回退逻辑。
func postgresConnConfig(cfg Config) (*pgconn.Config, error) {
	u := &url.URL{
		Scheme: "postgresql",
		Host:   joinHostPort(cfg.Host, cfg.Port),
		Path:   "/" + cfg.Database,
		User:   url.UserPassword(cfg.User, cfg.Password),
	}
	query := u.Query()
	query.Set("sslmode", cfg.TLSMode)
	if cfg.TLSCAFile != "" && (cfg.TLSMode == "verify-ca" || cfg.TLSMode == "verify-full") {
		query.Set("sslrootcert", cfg.TLSCAFile)
	}
	query.Set("connect_timeout", strconv.Itoa(int(cfg.ConnectTimeout.Seconds())))
	u.RawQuery = query.Encode()

	pgConfig, err := pgconn.ParseConfig(u.String())
	if err != nil {
		return nil, fmt.Errorf("无效的 PostgreSQL 连接设置：%w", err)
	}
	pgConfig.ConnectTimeout = cfg.ConnectTimeout
	return pgConfig, nil
}

func (c *postgresConnection) Execute(ctx context.Context, sqlText string) (*Result, error) {
	mrr := c.conn.Exec(ctx, sqlText)

	result := &Result{}
	var (
		gotRowSet  bool
		commandTag pgconn.CommandTag
	)
	for mrr.NextResult() {
		reader := mrr.ResultReader()
		fields := reader.FieldDescriptions()

		if len(fields) > 0 && !gotRowSet {
			result.Columns = make([]string, len(fields))
			for i, field := range fields {
				result.Columns[i] = field.Name
			}
			gotRowSet = true
			for reader.NextRow() {
				rawValues := reader.Values()
				row := make([]Value, len(fields))
				for i := range fields {
					var raw []byte
					if i < len(rawValues) {
						raw = rawValues[i]
					}
					value, err := postgresValue(raw, fields[i].DataTypeOID)
					if err != nil {
						_ = mrr.Close()
						return nil, fmt.Errorf("解码第 %d 列失败：%w", i+1, err)
					}
					row[i] = value
				}
				result.Rows = append(result.Rows, row)
			}
		}

		tag, err := reader.Close()
		if err != nil {
			_ = mrr.Close()
			return nil, err
		}
		if !gotRowSet || len(fields) == 0 {
			if commandTag.String() == "" {
				commandTag = tag
			}
		}
	}
	if err := mrr.Close(); err != nil {
		return nil, err
	}

	if gotRowSet {
		return result, nil
	}

	if postgresReportsAffected(sqlText, commandTag) {
		result.RowsAffected = commandTag.RowsAffected()
		result.HasRowsAffected = true
	}
	return result, nil
}

func (c *postgresConnection) Close() error {
	return c.conn.Close(context.Background())
}

// postgresValue 把简单查询协议返回的原始文本转换为统一单元格。bytea 列的文本
// 形式会解码为二进制，其余类型原样保留服务端文本，避免数值精度损失。
func postgresValue(raw []byte, typeOID uint32) (Value, error) {
	if raw == nil {
		return NullValue(), nil
	}
	if typeOID == postgresByteaOID {
		decoded, err := decodeBytea(raw)
		if err != nil {
			return Value{}, err
		}
		return BinaryValue(decoded), nil
	}
	return TextValue(string(raw)), nil
}

// decodeBytea 解码 bytea 的文本输出格式：十六进制格式（\x...）以及旧式
// escape 格式（反斜杠转义和三位八进制）。
func decodeBytea(raw []byte) ([]byte, error) {
	if len(raw) >= 2 && raw[0] == '\\' && (raw[1] == 'x' || raw[1] == 'X') {
		decoded, err := hex.DecodeString(string(raw[2:]))
		if err != nil {
			return nil, fmt.Errorf("无效的 bytea 十六进制文本：%w", err)
		}
		return decoded, nil
	}

	decoded := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); {
		if raw[i] != '\\' {
			decoded = append(decoded, raw[i])
			i++
			continue
		}
		if i+1 < len(raw) && raw[i+1] == '\\' {
			decoded = append(decoded, '\\')
			i += 2
			continue
		}
		if i+3 < len(raw) && isOctalDigit(raw[i+1]) && isOctalDigit(raw[i+2]) && isOctalDigit(raw[i+3]) {
			value := int(raw[i+1]-'0')*64 + int(raw[i+2]-'0')*8 + int(raw[i+3]-'0')
			if value > 255 {
				return nil, fmt.Errorf("bytea 八进制转义 %q 超出字节范围", string(raw[i:i+4]))
			}
			decoded = append(decoded, byte(value))
			i += 4
			continue
		}
		return nil, fmt.Errorf("无效的 bytea 转义序列，位置 %d", i)
	}
	return decoded, nil
}

func isOctalDigit(b byte) bool {
	return b >= '0' && b <= '7'
}

// postgresReportsAffected 判断命令标签是否应报告受影响行数。INSERT、UPDATE、
// DELETE 即使影响 0 行也报告；MERGE 通过标签前缀识别；DDL 不报告。
func postgresReportsAffected(sqlText string, tag pgconn.CommandTag) bool {
	if tag.Insert() || tag.Update() || tag.Delete() {
		return true
	}
	if strings.HasPrefix(tag.String(), "MERGE ") {
		return true
	}
	info := sqlscan.Analyze(sqlText)
	return info.MainKeyword == "MERGE"
}
