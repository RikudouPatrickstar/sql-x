-- MariaDB 类型覆盖测试数据。
-- 每一行代表一类场景：1=常规值，2=全 NULL，3=空值/边界值。
-- 在 MySQL 通用类型基础上增加了 MariaDB 的 UUID 与 INET6 类型。

SET NAMES utf8mb4;

DROP TABLE IF EXISTS sqlx_type_matrix;

CREATE TABLE sqlx_type_matrix (
  id INT PRIMARY KEY,
  c_tinyint TINYINT,
  c_unsigned TINYINT UNSIGNED,
  c_smallint SMALLINT,
  c_int INT,
  c_bigint BIGINT,
  c_decimal DECIMAL(30, 10),
  c_float FLOAT,
  c_double DOUBLE,
  c_bit BIT(8),
  c_bool BOOLEAN,
  c_year YEAR,
  c_char CHAR(5),
  c_varchar VARCHAR(100),
  c_text TEXT,
  c_binary BINARY(4),
  c_varbinary VARBINARY(16),
  c_blob BLOB,
  c_longblob LONGBLOB,
  c_date DATE,
  c_time TIME(6),
  c_datetime DATETIME(6),
  c_timestamp TIMESTAMP(6) NULL,
  c_enum ENUM('happy', 'sad'),
  c_set SET('a', 'b', 'c'),
  c_json JSON,
  c_geometry GEOMETRY,
  c_uuid UUID,
  c_inet6 INET6
) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_general_ci;

INSERT INTO sqlx_type_matrix VALUES (
  1,
  -128,
  255,
  -32768,
  2147483647,
  9223372036854775807,
  12345678901234567890.1234567890,
  3.14159,
  3.141592653589793,
  b'10101010',
  TRUE,
  2025,
  'ab',
  '张三 😀 O''Reilly',
  'line1\nline2\ttab|pipe\\slash',
  x'00ff10ab',
  x'00ff10',
  x'00ff10deadbeef',
  x'616263',
  '2025-01-02',
  '03:04:05.123456',
  '2025-01-02 03:04:05.123456',
  '2025-01-02 03:04:05.123456',
  'happy',
  'a,c',
  '{"a":1,"name":"张三"}',
  ST_GeomFromText('POINT(1 2)'),
  '123e4567-e89b-12d3-a456-426614174000',
  '2001:db8::1'
);

INSERT INTO sqlx_type_matrix (id) VALUES (2);

INSERT INTO sqlx_type_matrix VALUES (
  3,
  0,
  0,
  0,
  0,
  -9223372036854775808,
  -0.0000000001,
  -0.5,
  -0.5,
  b'00000000',
  FALSE,
  1970,
  '',
  '',
  '',
  x'00000000',
  x'',
  x'',
  x'',
  '1970-01-01',
  '00:00:00.000000',
  '1970-01-01 00:00:00.000000',
  '1970-01-01 00:00:01.000000',
  'sad',
  '',
  'null',
  ST_GeomFromText('POINT(0 0)'),
  '00000000-0000-0000-0000-000000000000',
  '::1'
);
