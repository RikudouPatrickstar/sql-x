-- SQLite 类型覆盖测试数据。
-- 每一行代表一类场景：1=常规值，2=全 NULL，3=空值/边界值。
-- SQLite 使用动态类型；c_decimal_text 以 TEXT 保存，避免 NUMERIC 亲和性把高精度小数转成 REAL。

DROP TABLE IF EXISTS sqlx_type_matrix;

CREATE TABLE sqlx_type_matrix (
  id INTEGER PRIMARY KEY,
  c_integer INTEGER,
  c_bigint INTEGER,
  c_real REAL,
  c_numeric NUMERIC,
  c_decimal_text TEXT,
  c_boolean BOOLEAN,
  c_char CHAR(5),
  c_varchar VARCHAR(100),
  c_text TEXT,
  c_blob BLOB,
  c_date DATE,
  c_time TIME,
  c_datetime DATETIME,
  c_json JSON
);

INSERT INTO sqlx_type_matrix VALUES (
  1,
  2147483647,
  9223372036854775807,
  3.141592653589793,
  12345.6789,
  '12345678901234567890.1234567890',
  1,
  'ab',
  '张三 😀 O''Reilly',
  'line1' || char(10) || 'line2' || char(9) || 'tab|pipe\slash',
  x'00ff10deadbeef',
  '2025-01-02',
  '03:04:05.123456',
  '2025-01-02 03:04:05.123456',
  '{"a":1,"name":"张三"}'
);

INSERT INTO sqlx_type_matrix (id) VALUES (2);

INSERT INTO sqlx_type_matrix VALUES (
  3,
  0,
  -9223372036854775808,
  -0.5,
  -0.5,
  '',
  0,
  '',
  '',
  '',
  x'',
  '1970-01-01',
  '00:00:00',
  '1970-01-01 00:00:00',
  'null'
);
