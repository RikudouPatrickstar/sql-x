#!/usr/bin/env bash
# 使用 Docker 启动 PostgreSQL、MySQL、MariaDB、SQL Server 和 Oracle Free，
# 然后运行 internal/db 中由环境变量启用的集成测试。SQLite 使用纯 Go 内存库，
# 不依赖 Docker。
set -euo pipefail

if ! command -v docker >/dev/null 2>&1; then
  echo "错误：未找到 docker，无法运行集成测试。" >&2
  exit 1
fi
if ! docker info >/dev/null 2>&1; then
  echo "错误：Docker 守护进程不可用。" >&2
  exit 1
fi

REPO_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$REPO_ROOT"

RUN_ID="$$"
CONTAINERS=()

cleanup() {
  for container in "${CONTAINERS[@]:-}"; do
    docker rm -f "$container" >/dev/null 2>&1 || true
  done
}
trap cleanup EXIT

start_container() {
  local name="$1"
  shift
  CONTAINERS+=("$name")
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
  docker logs --tail 30 "$name" >&2 || true
  return 1
}

echo "启动测试数据库容器..."
PG="sql-x-it-pg-${RUN_ID}"
MYSQL="sql-x-it-mysql-${RUN_ID}"
MARIADB="sql-x-it-mariadb-${RUN_ID}"
MSSQL="sql-x-it-mssql-${RUN_ID}"
ORACLE="sql-x-it-oracle-${RUN_ID}"

start_container "$PG" \
  -e POSTGRES_USER=sqlx -e POSTGRES_PASSWORD=sqlx_pg_pass -e POSTGRES_DB=sqlx \
  -p 127.0.0.1::5432 postgres:17-alpine

start_container "$MYSQL" \
  -e MYSQL_ROOT_PASSWORD=sqlx_root_pass -e MYSQL_DATABASE=sqlx \
  -e MYSQL_USER=sqlx -e MYSQL_PASSWORD=sqlx_mysql_pass \
  -p 127.0.0.1::3306 mysql:8.4

start_container "$MARIADB" \
  -e MARIADB_ROOT_PASSWORD=sqlx_root_pass -e MARIADB_DATABASE=sqlx \
  -e MARIADB_USER=sqlx -e MARIADB_PASSWORD=sqlx_mariadb_pass \
  -p 127.0.0.1::3306 mariadb:11.4

start_container "$MSSQL" \
  -e ACCEPT_EULA=Y -e 'MSSQL_SA_PASSWORD=Str0ng!Passw0rd' -e MSSQL_PID=Developer \
  -p 127.0.0.1::1433 mcr.microsoft.com/mssql/server:2022-latest

start_container "$ORACLE" \
  -e ORACLE_PASSWORD='SqlxOracle12345' -e APP_USER=sqlx -e APP_USER_PASSWORD=sqlx_oracle_pass \
  -p 127.0.0.1::1521 gvenzl/oracle-free:23-slim-faststart

echo "等待数据库就绪（首次运行需要拉取镜像，可能耗时较长）..."
wait_until "$PG" 120 docker exec "$PG" pg_isready -U sqlx -d sqlx
wait_until "$MYSQL" 180 docker exec "$MYSQL" mysqladmin ping -h 127.0.0.1 -uroot -psqlx_root_pass --silent
wait_until "$MARIADB" 180 docker exec "$MARIADB" mariadb -h 127.0.0.1 -uroot -psqlx_root_pass -e 'SELECT 1'
wait_until "$MSSQL" 180 docker exec "$MSSQL" /opt/mssql-tools18/bin/sqlcmd -S localhost -U sa -P 'Str0ng!Passw0rd' -C -Q 'SELECT 1'
wait_until "$ORACLE" 300 docker exec "$ORACLE" /opt/oracle/healthcheck.sh

export SQL_X_TEST_POSTGRES_HOST=127.0.0.1
export SQL_X_TEST_POSTGRES_PORT="$(container_port "$PG" 5432)"
export SQL_X_TEST_POSTGRES_USER=sqlx
export SQL_X_TEST_POSTGRES_PASSWORD=sqlx_pg_pass
export SQL_X_TEST_POSTGRES_DATABASE=sqlx
export SQL_X_TEST_POSTGRES_TLS_MODE=disable

export SQL_X_TEST_MYSQL_HOST=127.0.0.1
export SQL_X_TEST_MYSQL_PORT="$(container_port "$MYSQL" 3306)"
export SQL_X_TEST_MYSQL_USER=sqlx
export SQL_X_TEST_MYSQL_PASSWORD=sqlx_mysql_pass
export SQL_X_TEST_MYSQL_DATABASE=sqlx
# MySQL 官方镜像默认启用自签名 TLS，使用 prefer 覆盖实际加密路径。
export SQL_X_TEST_MYSQL_TLS_MODE=prefer

export SQL_X_TEST_MARIADB_HOST=127.0.0.1
export SQL_X_TEST_MARIADB_PORT="$(container_port "$MARIADB" 3306)"
export SQL_X_TEST_MARIADB_USER=sqlx
export SQL_X_TEST_MARIADB_PASSWORD=sqlx_mariadb_pass
export SQL_X_TEST_MARIADB_DATABASE=sqlx
export SQL_X_TEST_MARIADB_TLS_MODE=disable

export SQL_X_TEST_SQLSERVER_HOST=127.0.0.1
export SQL_X_TEST_SQLSERVER_PORT="$(container_port "$MSSQL" 1433)"
export SQL_X_TEST_SQLSERVER_USER=sa
export SQL_X_TEST_SQLSERVER_PASSWORD='Str0ng!Passw0rd'
export SQL_X_TEST_SQLSERVER_DATABASE=master
# SQL Server 镜像默认使用自签名证书，prefer 会走加密连接且不校验证书。
export SQL_X_TEST_SQLSERVER_TLS_MODE=prefer

export SQL_X_TEST_ORACLE_HOST=127.0.0.1
export SQL_X_TEST_ORACLE_PORT="$(container_port "$ORACLE" 1521)"
export SQL_X_TEST_ORACLE_USER=sqlx
export SQL_X_TEST_ORACLE_PASSWORD=sqlx_oracle_pass
export SQL_X_TEST_ORACLE_DATABASE=FREEPDB1
export SQL_X_TEST_ORACLE_TLS_MODE=disable

echo "运行集成测试..."
go test "$@" ./internal/db -run '^TestIntegration' -count=1 -v
