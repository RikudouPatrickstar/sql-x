-- SQL Server 类型覆盖测试数据。
-- 每一行代表一类场景：1=常规值，2=全 NULL，3=空值/边界值。
-- VARCHAR 使用 ASCII 内容以避开默认排序规则的代码页限制，Unicode 由 NVARCHAR/NCHAR/NTEXT 覆盖。

IF OBJECT_ID('dbo.sqlx_type_matrix', 'U') IS NOT NULL
  DROP TABLE dbo.sqlx_type_matrix;

CREATE TABLE dbo.sqlx_type_matrix (
  id INT PRIMARY KEY,
  c_tinyint TINYINT,
  c_smallint SMALLINT,
  c_int INT,
  c_bigint BIGINT,
  c_decimal DECIMAL(30, 10),
  c_money MONEY,
  c_float FLOAT,
  c_real REAL,
  c_bit BIT,
  c_char CHAR(5),
  c_varchar VARCHAR(100),
  c_nvarchar NVARCHAR(100),
  c_text NTEXT,
  c_binary BINARY(4),
  c_varbinary VARBINARY(16),
  c_date DATE,
  c_time TIME(7),
  c_datetime DATETIME,
  c_datetime2 DATETIME2(7),
  c_smalldatetime SMALLDATETIME,
  c_datetimeoffset DATETIMEOFFSET(7),
  c_uuid UNIQUEIDENTIFIER,
  c_xml XML,
  c_variant SQL_VARIANT
);

INSERT INTO dbo.sqlx_type_matrix VALUES (
  1,
  255,
  -32768,
  2147483647,
  9223372036854775807,
  12345678901234567890.1234567890,
  1234.5678,
  3.141592653589793,
  3.14,
  1,
  'ab',
  'O''Reilly,line1',
  N'张三 😀 O''Reilly',
  N'line1' + NCHAR(10) + N'line2' + NCHAR(9) + N'tab|pipe\slash',
  0x00ff10ab,
  0x00ff10deadbeef,
  '2025-01-02',
  '03:04:05.1234567',
  '2025-01-02 03:04:05.123',
  '2025-01-02 03:04:05.1234567',
  '2025-01-02 03:04:00',
  '2025-01-02 03:04:05.1234567 +08:00',
  '123e4567-e89b-12d3-a456-426614174000',
  N'<root>值</root>',
  CAST(12345 AS INT)
);

INSERT INTO dbo.sqlx_type_matrix (id) VALUES (2);

INSERT INTO dbo.sqlx_type_matrix VALUES (
  3,
  0,
  0,
  0,
  -9223372036854775808,
  -0.0000000001,
  0,
  -0.5,
  -0.5,
  0,
  '',
  '',
  N'',
  N'',
  0x00000000,
  0x,
  '1970-01-01',
  '00:00:00',
  '1970-01-01 00:00:00',
  '1970-01-01 00:00:00',
  '1970-01-01 00:00:00',
  '1970-01-01 00:00:00 +00:00',
  '00000000-0000-0000-0000-000000000000',
  N'<empty/>',
  CAST(N'' AS NVARCHAR(10))
);
