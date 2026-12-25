#!/usr/bin/env bash
# 数据库字段类型覆盖测试。
#
# 依次启动 PostgreSQL、MySQL、MariaDB、SQL Server、Oracle 容器并加载
# scripts/type-fixtures/ 下的测试数据，SQLite 使用本地临时数据库文件。
# 每个数据库独立加载、执行集成测试后释放对应容器，避免同时占用过多内存。
#
# 用法：
#   ./scripts/type-coverage-test.sh            # 测试全部 6 类数据库
#   ./scripts/type-coverage-test.sh postgres   # 只测试指定数据库
#   SQL_X_TYPE_DEBUG=1 ./scripts/type-coverage-test.sh sqlite
# 可选数据库：sqlite postgres mysql mariadb sqlserver oracle
set -euo pipefail

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

FIXTURE_DIR="$REPO_ROOT/scripts/type-fixtures"
TMP_DIR="$(mktemp -d "${TMPDIR:-/tmp}/sql-x-type-coverage.XXXXXX")"
RUN_ID="$$"
CURRENT_CONTAINER=""

cleanup() {
  if [[ -n "$CURRENT_CONTAINER" ]]; then
    docker rm -f "$CURRENT_CONTAINER" >/dev/null 2>&1 || true
  fi
  rm -rf "$TMP_DIR"
}
trap cleanup EXIT

if [[ $# -eq 0 ]]; then
  TARGETS=(postgres mysql mariadb sqlserver oracle sqlite)
else
  TARGETS=("$@")
fi

for target in "${TARGETS[@]}"; do
  case "$target" in
    sqlite|postgres|mysql|mariadb|sqlserver|oracle) ;;
    *)
      echo "错误：不支持的数据库 ${target}。" >&2
      exit 2
      ;;
  esac
done

if [[ " ${TARGETS[*]} " != *" sqlite "* ]]; then
  if ! command -v docker >/dev/null 2>&1; then
    echo "错误：未找到 docker，无法运行网络数据库类型覆盖测试。" >&2
    exit 1
  fi
  if ! docker info >/dev/null 2>&1; then
    echo "错误：Docker 守护进程不可用。" >&2
    exit 1
  fi
fi

# 清理外部可能残留的测试环境变量，避免影响当前目标。
for name in ${!SQL_X_TEST_@}; do
  unset "$name"
done

echo "构建 sql-x 二进制..."
BIN="$TMP_DIR/sql-x"
go build -o "$BIN" ./cmd/sql-x

start_container() {
  local name="$1"
  shift
  CURRENT_CONTAINER="$name"
  docker rm -f "$name" >/dev/null 2>&1 || true
  docker run -d --rm --name "$name" "$@" >/dev/null
}

container_port() {
  local name="$1"
  local private_port="$2"
  docker port "$name" "${private_port}/tcp" | head -n 1 | awk -F: '{print $NF}'
}

wait_until() {
  local name="$1"
  local timeout="$2"
  shift 2
  local deadline=$((SECONDS + timeout))
  while (( SECONDS < deadline )); do
    if "$@" >/dev/null 2>&1; then
      return 0
    fi
    sleep 2
  done
  echo "错误：等待 ${name} 就绪超时，最近日志：" >&2
  docker logs --tail 40 "$name" >&2 || true
  return 1
}

load_sql_file() {
  # 将 SQL 文件复制进容器后用原生客户端执行，避免 stdin 方式在部分客户端上不可靠。
  local name="$1"
  local client_cmd="$2"
  local file="$3"
  docker cp "$file" "$name:/tmp/type-fixture.sql"
  docker exec "$name" sh -c "$client_cmd"
}

debug_dump_sqlite() {
  if [[ "${SQL_X_TYPE_DEBUG:-}" != "1" ]]; then
    return 0
  fi
  "$BIN" -e "SELECT * FROM sqlx_type_matrix ORDER BY id" \
    --driver sqlite --path "$SQL_X_TEST_SQLITE_PATH" --format json
}

debug_dump_conn() {
  if [[ "${SQL_X_TYPE_DEBUG:-}" != "1" ]]; then
    return 0
  fi
  local driver="$1" tls="$2" host="$3" port="$4" user="$5" password="$6" database="$7"
  "$BIN" -e "SELECT * FROM sqlx_type_matrix ORDER BY id" \
    --driver "$driver" \
    --host "$host" --port "$port" \
    --user "$user" --password "$password" \
    --database "$database" --tls-mode "$tls" --format json
}

run_tests() {
  local label="$1"
  echo "运行 ${label} 类型覆盖测试..."
  go test ./internal/db ./internal/app -run '^TestIntegrationTypeCoverage' -count=1 -v
}

for target in "${TARGETS[@]}"; do
  echo
  echo "==== 类型覆盖测试：${target} ===="
  CURRENT_CONTAINER=""

  case "$target" in
    sqlite)
      export SQL_X_TEST_SQLITE_PATH="$TMP_DIR/sqlite-type-matrix.db"
      python3 - "$SQL_X_TEST_SQLITE_PATH" "$FIXTURE_DIR/sqlite.sql" <<'PY'
import sqlite3
import sys

with open(sys.argv[2], "r", encoding="utf-8") as fixture:
    sql = fixture.read()

connection = sqlite3.connect(sys.argv[1])
connection.executescript(sql)
connection.commit()
connection.close()
PY
      debug_dump_sqlite
      run_tests sqlite
      ;;

    postgres)
      name="sqlx-type-pg-${RUN_ID}"
      start_container "$name" \
        -e POSTGRES_USER=sqlx -e POSTGRES_PASSWORD=sqlx_pg_pass -e POSTGRES_DB=sqlx \
        -p 127.0.0.1::5432 postgres:17-alpine
      wait_until "$name" 120 docker exec "$name" pg_isready -U sqlx -d sqlx
      load_sql_file "$name" "psql -v ON_ERROR_STOP=1 -U sqlx -d sqlx -f /tmp/type-fixture.sql" "$FIXTURE_DIR/postgres.sql"
      export SQL_X_TEST_POSTGRES_HOST=127.0.0.1
      export SQL_X_TEST_POSTGRES_PORT="$(container_port "$name" 5432)"
      export SQL_X_TEST_POSTGRES_USER=sqlx
      export SQL_X_TEST_POSTGRES_PASSWORD=sqlx_pg_pass
      export SQL_X_TEST_POSTGRES_DATABASE=sqlx
      export SQL_X_TEST_POSTGRES_TLS_MODE=disable
      debug_dump_conn postgres disable \
        "$SQL_X_TEST_POSTGRES_HOST" "$SQL_X_TEST_POSTGRES_PORT" "$SQL_X_TEST_POSTGRES_USER" \
        "$SQL_X_TEST_POSTGRES_PASSWORD" "$SQL_X_TEST_POSTGRES_DATABASE"
      run_tests postgres
      docker rm -f "$name" >/dev/null 2>&1 || true
      CURRENT_CONTAINER=""
      unset SQL_X_TEST_POSTGRES_HOST SQL_X_TEST_POSTGRES_PORT SQL_X_TEST_POSTGRES_USER \
        SQL_X_TEST_POSTGRES_PASSWORD SQL_X_TEST_POSTGRES_DATABASE SQL_X_TEST_POSTGRES_TLS_MODE
      ;;

    mysql|mariadb)
      if [[ "$target" == "mysql" ]]; then
        name="sqlx-type-mysql-${RUN_ID}"
        start_container "$name" \
          -e MYSQL_ROOT_PASSWORD=sqlx_root_pass -e MYSQL_DATABASE=sqlx \
          -e MYSQL_USER=sqlx -e MYSQL_PASSWORD=sqlx_mysql_pass \
          -p 127.0.0.1::3306 mysql:8.4
        wait_until "$name" 180 docker exec "$name" mysqladmin ping -h 127.0.0.1 -uroot -psqlx_root_pass --silent
        load_sql_file "$name" "mysql -h 127.0.0.1 -uroot -psqlx_root_pass --default-character-set=utf8mb4 sqlx < /tmp/type-fixture.sql" "$FIXTURE_DIR/mysql.sql"
        prefix="SQL_X_TEST_MYSQL"
        export SQL_X_TEST_MYSQL_PASSWORD=sqlx_mysql_pass
        export SQL_X_TEST_MYSQL_TLS_MODE=prefer
        tls=prefer
        driver=mysql
        password=sqlx_mysql_pass
      else
        name="sqlx-type-mariadb-${RUN_ID}"
        start_container "$name" \
          -e MARIADB_ROOT_PASSWORD=sqlx_root_pass -e MARIADB_DATABASE=sqlx \
          -e MARIADB_USER=sqlx -e MARIADB_PASSWORD=sqlx_mariadb_pass \
          -p 127.0.0.1::3306 mariadb:11.4
        wait_until "$name" 180 docker exec "$name" mariadb -h 127.0.0.1 -uroot -psqlx_root_pass -e 'SELECT 1'
        load_sql_file "$name" "mariadb -h 127.0.0.1 -uroot -psqlx_root_pass --default-character-set=utf8mb4 sqlx < /tmp/type-fixture.sql" "$FIXTURE_DIR/mariadb.sql"
        prefix="SQL_X_TEST_MARIADB"
        export SQL_X_TEST_MARIADB_PASSWORD=sqlx_mariadb_pass
        export SQL_X_TEST_MARIADB_TLS_MODE=disable
        tls=disable
        driver=mariadb
        password=sqlx_mariadb_pass
      fi
      export "${prefix}_HOST=127.0.0.1"
      export "${prefix}_PORT=$(container_port "$name" 3306)"
      export "${prefix}_USER=sqlx"
      export "${prefix}_DATABASE=sqlx"
      debug_dump_conn "$driver" "$tls" "127.0.0.1" "$(container_port "$name" 3306)" \
        "sqlx" "$password" "sqlx"
      run_tests "$target"
      docker rm -f "$name" >/dev/null 2>&1 || true
      CURRENT_CONTAINER=""
      unset "${prefix}_HOST" "${prefix}_PORT" "${prefix}_USER" "${prefix}_PASSWORD" \
        "${prefix}_DATABASE" "${prefix}_TLS_MODE"
      ;;

    sqlserver)
      name="sqlx-type-mssql-${RUN_ID}"
      start_container "$name" \
        -e ACCEPT_EULA=Y -e 'MSSQL_SA_PASSWORD=Str0ng!Passw0rd' -e MSSQL_PID=Developer \
        -p 127.0.0.1::1433 mcr.microsoft.com/mssql/server:2022-latest
      wait_until "$name" 180 docker exec "$name" /opt/mssql-tools18/bin/sqlcmd \
        -S localhost -U sa -P 'Str0ng!Passw0rd' -C -Q 'SELECT 1'
      load_sql_file "$name" "/opt/mssql-tools18/bin/sqlcmd -S localhost -U sa -P 'Str0ng!Passw0rd' -C -b -d master -i /tmp/type-fixture.sql" "$FIXTURE_DIR/sqlserver.sql"
      export SQL_X_TEST_SQLSERVER_HOST=127.0.0.1
      export SQL_X_TEST_SQLSERVER_PORT="$(container_port "$name" 1433)"
      export SQL_X_TEST_SQLSERVER_USER=sa
      export SQL_X_TEST_SQLSERVER_PASSWORD='Str0ng!Passw0rd'
      export SQL_X_TEST_SQLSERVER_DATABASE=master
      export SQL_X_TEST_SQLSERVER_TLS_MODE=prefer
      debug_dump_conn sqlserver prefer \
        "$SQL_X_TEST_SQLSERVER_HOST" "$SQL_X_TEST_SQLSERVER_PORT" "$SQL_X_TEST_SQLSERVER_USER" \
        "$SQL_X_TEST_SQLSERVER_PASSWORD" "$SQL_X_TEST_SQLSERVER_DATABASE"
      run_tests sqlserver
      docker rm -f "$name" >/dev/null 2>&1 || true
      CURRENT_CONTAINER=""
      unset SQL_X_TEST_SQLSERVER_HOST SQL_X_TEST_SQLSERVER_PORT SQL_X_TEST_SQLSERVER_USER \
        SQL_X_TEST_SQLSERVER_PASSWORD SQL_X_TEST_SQLSERVER_DATABASE SQL_X_TEST_SQLSERVER_TLS_MODE
      ;;

    oracle)
      name="sqlx-type-oracle-${RUN_ID}"
      start_container "$name" \
        -e ORACLE_PASSWORD='SqlxOracle12345' -e APP_USER=sqlx -e APP_USER_PASSWORD=sqlx_oracle_pass \
        -p 127.0.0.1::1521 gvenzl/oracle-free:23-slim-faststart
      wait_until "$name" 300 docker exec "$name" /opt/oracle/healthcheck.sh
      docker cp "$FIXTURE_DIR/oracle.sql" "$name:/tmp/type-fixture.sql"
      docker exec -e NLS_LANG=AMERICAN_AMERICA.AL32UTF8 "$name" \
        sqlplus -S -L 'sqlx/sqlx_oracle_pass@localhost:1521/FREEPDB1' @/tmp/type-fixture.sql
      export SQL_X_TEST_ORACLE_HOST=127.0.0.1
      export SQL_X_TEST_ORACLE_PORT="$(container_port "$name" 1521)"
      export SQL_X_TEST_ORACLE_USER=sqlx
      export SQL_X_TEST_ORACLE_PASSWORD=sqlx_oracle_pass
      export SQL_X_TEST_ORACLE_DATABASE=FREEPDB1
      export SQL_X_TEST_ORACLE_TLS_MODE=disable
      debug_dump_conn oracle disable \
        "$SQL_X_TEST_ORACLE_HOST" "$SQL_X_TEST_ORACLE_PORT" "$SQL_X_TEST_ORACLE_USER" \
        "$SQL_X_TEST_ORACLE_PASSWORD" "$SQL_X_TEST_ORACLE_DATABASE"
      run_tests oracle
      docker rm -f "$name" >/dev/null 2>&1 || true
      CURRENT_CONTAINER=""
      unset SQL_X_TEST_ORACLE_HOST SQL_X_TEST_ORACLE_PORT SQL_X_TEST_ORACLE_USER \
        SQL_X_TEST_ORACLE_PASSWORD SQL_X_TEST_ORACLE_DATABASE SQL_X_TEST_ORACLE_TLS_MODE
      ;;

  esac
done

echo
echo "全部类型覆盖测试完成。"
