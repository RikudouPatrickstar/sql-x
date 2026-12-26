package app

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"

	"sql-x/internal/config"
	"sql-x/internal/db"
	"sql-x/internal/meta"
	"sql-x/internal/output"
	"sql-x/internal/pager"
)

// handleMetaLine 解析并执行一行元命令。查询类命令带 Ctrl+C 取消能力；任何
// 单条命令的错误只打印到 stderr，随后继续交互会话。
func (s *interactiveSession) handleMetaLine(ctx context.Context, line string) (exit bool) {
	invocation, err := meta.Parse(line)
	if err != nil {
		fmt.Fprintf(s.stderr, "错误：%v\n", err)
		return false
	}

	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt)
	defer signal.Stop(signals)

	canceled, dispatchErr := executeWithCancel(ctx, signals, func(stmtCtx context.Context) error {
		var err error
		exit, err = s.dispatchMeta(stmtCtx, invocation)
		return err
	})
	if canceled {
		fmt.Fprintln(s.stderr, "操作已取消")
		return false
	}
	if dispatchErr != nil {
		fmt.Fprintf(s.stderr, "错误：%v\n", dispatchErr)
		return false
	}
	return exit
}

// dispatchMeta 按命令名分派元命令。解析层已经保证命令名属于注册表。
func (s *interactiveSession) dispatchMeta(ctx context.Context, invocation meta.Invocation) (bool, error) {
	switch invocation.Name {
	case "help":
		return false, s.metaHelp(invocation)
	case "quit":
		if err := validateArgCount(invocation, 0, 0); err != nil {
			return false, err
		}
		return true, nil
	case "conninfo":
		if err := validateArgCount(invocation, 0, 0); err != nil {
			return false, err
		}
		return false, s.metaConnInfo(ctx)
	case "connections":
		if err := validateArgCount(invocation, 0, 0); err != nil {
			return false, err
		}
		return false, s.metaConnections(ctx)
	case "connect":
		if err := validateArgCount(invocation, 1, 1); err != nil {
			return false, err
		}
		return false, s.metaConnect(ctx, invocation.Args[0].Value)
	case "use":
		if err := validateArgCount(invocation, 1, 1); err != nil {
			return false, err
		}
		return false, s.metaUse(ctx, invocation.Args[0].Value)
	case "databases":
		if err := validateArgCount(invocation, 0, 1); err != nil {
			return false, err
		}
		return false, s.metaDatabases(ctx, invocation)
	case "schemas":
		if err := validateArgCount(invocation, 0, 1); err != nil {
			return false, err
		}
		return false, s.metaSchemas(ctx, invocation)
	case "tables":
		if err := validateArgCount(invocation, 0, 1); err != nil {
			return false, err
		}
		return false, s.metaRelations(ctx, invocation, db.RelationTable)
	case "views":
		if err := validateArgCount(invocation, 0, 1); err != nil {
			return false, err
		}
		return false, s.metaRelations(ctx, invocation, db.RelationView)
	case "indexes":
		if err := validateArgCount(invocation, 0, 1); err != nil {
			return false, err
		}
		return false, s.metaIndexes(ctx, invocation)
	case "describe":
		if err := validateArgCount(invocation, 1, 1); err != nil {
			return false, err
		}
		return false, s.metaDescribe(ctx, invocation)
	case "format":
		if err := validateArgCount(invocation, 0, 1); err != nil {
			return false, err
		}
		return false, s.metaFormat(invocation)
	case "pager":
		if err := validateArgCount(invocation, 0, 1); err != nil {
			return false, err
		}
		return false, s.metaPager(invocation)
	default:
		return false, fmt.Errorf("未知元命令 %s。使用 \\help 查看全部命令", invocation.Name)
	}
}

// validateArgCount 按命令用法校验参数个数。
func validateArgCount(invocation meta.Invocation, minimum, maximum int) error {
	if len(invocation.Args) >= minimum && len(invocation.Args) <= maximum {
		return nil
	}
	command, _ := meta.Lookup(invocation.Name)
	if len(invocation.Args) < minimum {
		return fmt.Errorf("参数不足，用法：%s", meta.FormatUsage(command))
	}
	return fmt.Errorf("参数过多，用法：%s", meta.FormatUsage(command))
}

// metaHelp 输出全部帮助或单个命令帮助。
func (s *interactiveSession) metaHelp(invocation meta.Invocation) error {
	if len(invocation.Args) == 0 {
		fmt.Fprint(s.stderr, meta.HelpText())
		return nil
	}
	text, err := meta.TopicHelp(invocation.Args[0].Value)
	if err != nil {
		return err
	}
	fmt.Fprint(s.stderr, text)
	return nil
}

// metaConnInfo 把当前生效的连接信息写入 stderr，不包含密码。支持独立 schema
// 的驱动会实时查询会话状态，查询失败只输出警告，不影响其余信息。
func (s *interactiveSession) metaConnInfo(ctx context.Context) error {
	name := s.settings.ConnectionName
	if name == "" {
		name = "<无>"
	}
	fmt.Fprintf(s.stderr, "连接名：%s\n", name)
	fmt.Fprintf(s.stderr, "驱动：%s\n", s.settings.Driver)
	if s.settings.Driver.IsSQLite() {
		fmt.Fprintf(s.stderr, "文件：%s\n", s.settings.Path)
		return nil
	}
	fmt.Fprintf(s.stderr, "主机：%s\n", s.settings.Host)
	fmt.Fprintf(s.stderr, "端口：%d\n", s.settings.Port)
	fmt.Fprintf(s.stderr, "数据库：%s\n", s.settings.Database)
	s.printCurrentSchema(ctx)
	fmt.Fprintf(s.stderr, "用户：%s\n", s.settings.User)
	return nil
}

// currentSchemaLabel 返回驱动文档中对 schema 的原生中文称呼。
// MySQL/MariaDB 的 schema 与数据库同名，SQLite 没有独立 schema，返回空字符串。
func currentSchemaLabel(driver config.Driver) string {
	switch driver {
	case config.DriverPostgres:
		return "模式"
	case config.DriverSQLServer:
		return "架构"
	case config.DriverOracle:
		return "方案"
	default:
		return ""
	}
}

// printCurrentSchema 显示 PostgreSQL 模式、SQL Server 架构或 Oracle 方案。
// 不支持独立 schema 的驱动不输出这一行。
func (s *interactiveSession) printCurrentSchema(ctx context.Context) {
	label := currentSchemaLabel(s.settings.Driver)
	if label == "" {
		return
	}
	inspector, err := s.inspector()
	if err != nil {
		fmt.Fprintf(s.stderr, "警告：查询当前%s失败：%v\n", label, err)
		return
	}
	schema, err := inspector.CurrentSchema(ctx)
	if err != nil {
		fmt.Fprintf(s.stderr, "警告：%v\n", err)
		return
	}
	if schema != "" {
		fmt.Fprintf(s.stderr, "%s：%s\n", label, schema)
	}
}

// metaConnections 列出配置文件中的命名连接。目标来自配置文件而不是命令行
// 覆盖或 \use 临时值，因此能清楚展示 \connect 将切换到的位置。
func (s *interactiveSession) metaConnections(ctx context.Context) error {
	names, err := config.ConnectionNames(s.settings.ConfigPath)
	if err != nil {
		return err
	}
	rows := make([][]db.Value, 0, len(names))
	for _, name := range names {
		target := "（配置无效）"
		if resolved, resolveErr := config.ResolveNamed(s.settings.ConfigPath, name); resolveErr == nil {
			target = resolved.Describe()
		}
		rows = append(rows, []db.Value{
			db.TextValue(name),
			boolResultValue(s.settings.ConnectionName == name),
			db.TextValue(target),
		})
	}
	return s.writeMetaResult(ctx, &db.Result{
		Columns: []string{"name", "current", "target"},
		Rows:    rows,
	})
}

// metaConnect 从配置文件重新解析命名连接，成功建立新连接后才替换当前连接。
func (s *interactiveSession) metaConnect(ctx context.Context, name string) error {
	if strings.TrimSpace(name) == "" {
		return fmt.Errorf("连接名称不能为空")
	}
	newSettings, err := config.ResolveNamed(s.settings.ConfigPath, name)
	if err != nil {
		return err
	}
	newConn, err := openSettings(ctx, newSettings)
	if err != nil {
		return err
	}
	s.replaceConnection(newConn, newSettings)
	fmt.Fprintf(s.stderr, "已切换到连接 %s\n", name)
	return nil
}

// metaUse 复制当前设置，仅替换数据库或 SQLite 路径后重新连接。连接失败时原
// 连接和提示符保持不变。
func (s *interactiveSession) metaUse(ctx context.Context, target string) error {
	if strings.TrimSpace(target) == "" {
		return fmt.Errorf("数据库名或 SQLite 文件路径不能为空")
	}
	newSettings := *s.settings
	if newSettings.Driver.IsSQLite() {
		newSettings.Path = target
	} else {
		newSettings.Database = target
	}
	newConn, err := openSettings(ctx, &newSettings)
	if err != nil {
		return err
	}
	s.replaceConnection(newConn, &newSettings)
	fmt.Fprintln(s.stderr, switchTargetMessage(&newSettings))
	return nil
}

// switchTargetMessage 生成 \use 成功后的简短提示，不输出完整连接串。
func switchTargetMessage(settings *config.Settings) string {
	switch {
	case settings.Driver.IsSQLite():
		return "已切换到文件 " + settings.Path
	case settings.Driver == config.DriverOracle:
		return "已切换到服务 " + settings.Database
	default:
		return "已切换到数据库 " + settings.Database
	}
}

// metaDatabases 列出数据库并按可选模式过滤。
func (s *interactiveSession) metaDatabases(ctx context.Context, invocation meta.Invocation) error {
	pattern, err := optionalPattern(invocation, true)
	if err != nil {
		return err
	}
	inspector, err := s.inspector()
	if err != nil {
		return err
	}
	items, err := inspector.Databases(ctx)
	if err != nil {
		return err
	}
	filtered := make([]db.DatabaseInfo, 0, len(items))
	for _, item := range items {
		if pattern == nil || pattern.Match(item.Name) {
			filtered = append(filtered, item)
		}
	}
	sort.Slice(filtered, func(i, j int) bool { return filtered[i].Name < filtered[j].Name })
	rows := make([][]db.Value, 0, len(filtered))
	for _, item := range filtered {
		rows = append(rows, []db.Value{db.TextValue(item.Name), boolResultValue(item.Current)})
	}
	return s.writeMetaResult(ctx, &db.Result{Columns: []string{"name", "current"}, Rows: rows})
}

// metaSchemas 列出 schema 并按可选模式过滤。
func (s *interactiveSession) metaSchemas(ctx context.Context, invocation meta.Invocation) error {
	pattern, err := optionalPattern(invocation, true)
	if err != nil {
		return err
	}
	inspector, err := s.inspector()
	if err != nil {
		return err
	}
	items, err := inspector.Schemas(ctx)
	if err != nil {
		return err
	}
	filtered := make([]db.SchemaInfo, 0, len(items))
	for _, item := range items {
		if pattern == nil || pattern.Match(item.Name) {
			filtered = append(filtered, item)
		}
	}
	sort.Slice(filtered, func(i, j int) bool { return filtered[i].Name < filtered[j].Name })
	rows := make([][]db.Value, 0, len(filtered))
	for _, item := range filtered {
		rows = append(rows, []db.Value{db.TextValue(item.Name), db.TextValue(item.Owner)})
	}
	return s.writeMetaResult(ctx, &db.Result{Columns: []string{"name", "owner"}, Rows: rows})
}

// metaRelations 列出表或视图，按 schema 和对象模式在客户端过滤。
func (s *interactiveSession) metaRelations(ctx context.Context, invocation meta.Invocation, kind db.RelationKind) error {
	var reference meta.Reference
	if len(invocation.Args) == 1 {
		parsed, err := meta.ParseReference(invocation.Args[0].Raw, true)
		if err != nil {
			return err
		}
		reference = parsed
	} else {
		object, err := meta.ParsePattern("*", true)
		if err != nil {
			return err
		}
		reference = meta.Reference{Object: object}
	}
	inspector, err := s.inspector()
	if err != nil {
		return err
	}
	items, err := inspector.Relations(ctx, kind)
	if err != nil {
		return err
	}
	filtered := filterRelations(items, reference, s.settings.Driver)
	rows := make([][]db.Value, 0, len(filtered))
	for _, item := range filtered {
		rows = append(rows, []db.Value{db.TextValue(item.Schema), db.TextValue(item.Name)})
	}
	return s.writeMetaResult(ctx, &db.Result{Columns: []string{"schema", "name"}, Rows: rows})
}

// metaIndexes 列出全部用户索引或某一张表的索引。指定表名时先在关系列表中
// 解析真实 schema 和名称，再以参数化查询读取索引。
func (s *interactiveSession) metaIndexes(ctx context.Context, invocation meta.Invocation) error {
	inspector, err := s.inspector()
	if err != nil {
		return err
	}
	var items []db.IndexInfo
	if len(invocation.Args) == 0 {
		all, err := inspector.Indexes(ctx, "", "")
		if err != nil {
			return err
		}
		for _, item := range all {
			if !isSystemSchema(s.settings.Driver, item.Schema) {
				items = append(items, item)
			}
		}
	} else {
		reference, err := meta.ParseReference(invocation.Args[0].Raw, false)
		if err != nil {
			return err
		}
		target, err := s.resolveRelation(ctx, inspector, reference, []db.RelationKind{db.RelationTable}, "表", invocation.Args[0].Value)
		if err != nil {
			return err
		}
		items, err = inspector.Indexes(ctx, target.Schema, target.Name)
		if err != nil {
			return err
		}
	}
	sort.Slice(items, func(i, j int) bool {
		if items[i].Schema != items[j].Schema {
			return items[i].Schema < items[j].Schema
		}
		if items[i].Table != items[j].Table {
			return items[i].Table < items[j].Table
		}
		return items[i].Name < items[j].Name
	})
	rows := make([][]db.Value, 0, len(items))
	for _, item := range items {
		rows = append(rows, []db.Value{
			db.TextValue(item.Schema),
			db.TextValue(item.Table),
			db.TextValue(item.Name),
			boolResultValue(item.Unique),
			boolResultValue(item.Primary),
			db.TextValue(strings.Join(item.Columns, ", ")),
		})
	}
	return s.writeMetaResult(ctx, &db.Result{
		Columns: []string{"schema", "table", "name", "unique", "primary", "columns"},
		Rows:    rows,
	})
}

// metaDescribe 解析表或视图的真实标识符，然后返回列结构。
func (s *interactiveSession) metaDescribe(ctx context.Context, invocation meta.Invocation) error {
	reference, err := meta.ParseReference(invocation.Args[0].Raw, false)
	if err != nil {
		return err
	}
	inspector, err := s.inspector()
	if err != nil {
		return err
	}
	target, err := s.resolveRelation(
		ctx, inspector, reference,
		[]db.RelationKind{db.RelationTable, db.RelationView},
		"表或视图", invocation.Args[0].Value,
	)
	if err != nil {
		return err
	}
	columns, err := inspector.Describe(ctx, target.Schema, target.Name)
	if err != nil {
		return err
	}
	rows := make([][]db.Value, 0, len(columns))
	for _, column := range columns {
		var defaultValue db.Value
		if column.Default == nil {
			defaultValue = db.NullValue()
		} else {
			defaultValue = db.TextValue(*column.Default)
		}
		rows = append(rows, []db.Value{
			db.TextValue(strconv.Itoa(column.Position)),
			db.TextValue(column.Name),
			db.TextValue(column.Type),
			boolResultValue(column.Nullable),
			defaultValue,
			boolResultValue(column.PrimaryKey),
		})
	}
	return s.writeMetaResult(ctx, &db.Result{
		Columns: []string{"position", "column", "type", "nullable", "default", "primary_key"},
		Rows:    rows,
	})
}

// metaFormat 查看或切换当前会话的输出格式。只修改内存中的 plan，不改变
// --no-header 等启动设置，也不写配置文件。
func (s *interactiveSession) metaFormat(invocation meta.Invocation) error {
	if len(invocation.Args) == 0 {
		fmt.Fprintf(s.stderr, "当前输出格式：%s\n可选格式：%s\n", s.plan.Format, strings.Join(output.FormatNames(), "、"))
		return nil
	}
	format, err := output.ParseFormat(invocation.Args[0].Value)
	if err != nil {
		return err
	}
	s.plan.Format = format
	fmt.Fprintf(s.stderr, "输出格式已切换为 %s\n", format)
	return nil
}

// metaPager 查看或切换当前会话的分页查看器模式。
func (s *interactiveSession) metaPager(invocation meta.Invocation) error {
	if len(invocation.Args) == 0 {
		fmt.Fprintf(s.stderr, "当前分页模式：%s\n可选值：auto、on、off\n", s.pagerMode)
		return nil
	}
	mode := pagerMode(strings.ToLower(strings.TrimSpace(invocation.Args[0].Value)))
	switch mode {
	case pagerAuto, pagerOn, pagerOff:
	default:
		return fmt.Errorf("未知的分页模式 %q（可选值：auto、on、off）", invocation.Args[0].Value)
	}
	s.pagerMode = mode
	fmt.Fprintf(s.stderr, "分页模式已切换为 %s\n", mode)
	return nil
}

// writeMetaResult 按当前会话的输出计划写出元命令结果集及状态摘要。终端下启用
// 查看器时使用内存结果数据源，与 SQL 查询共用同一个分页界面。
func (s *interactiveSession) writeMetaResult(ctx context.Context, result *db.Result) error {
	if !result.HasRowSet() || !s.pagerEnabled() {
		return writeResult(result, s.plan, s.stdout, s.stderr)
	}
	source := newResultRowSource(result)
	outcome, runErr := pager.Run(pager.Config{
		Source:        source,
		Format:        s.plan.Format,
		IncludeHeader: s.plan.IncludeHeader,
		Context:       ctx,
	})
	if runErr != nil {
		return writeResult(result, s.plan, s.stdout, s.stderr)
	}
	if outcome.Interrupted {
		return ctx.Err()
	}
	if outcome.Direct != nil {
		return writeResult(outcome.Direct, s.plan, s.stdout, s.stderr)
	}
	if outcome.Error != nil {
		return outcome.Error
	}
	if outcome.Completed {
		fmt.Fprintf(s.stderr, "返回 %d 行\n", outcome.Loaded)
	} else {
		fmt.Fprintf(s.stderr, "已退出查看器，已读取 %d 行（结果未全部读取）\n", outcome.Loaded)
	}
	return nil
}

// inspector 获取当前连接的元数据查询能力。
func (s *interactiveSession) inspector() (db.Inspector, error) {
	inspector, ok := s.conn.(db.Inspector)
	if !ok {
		return nil, db.ErrUnsupported
	}
	return inspector, nil
}

// optionalPattern 读取可选的模式参数。没有参数时返回 nil。
func optionalPattern(invocation meta.Invocation, allowWildcards bool) (*meta.Pattern, error) {
	if len(invocation.Args) == 0 {
		return nil, nil
	}
	pattern, err := meta.ParsePattern(invocation.Args[0].Raw, allowWildcards)
	if err != nil {
		return nil, err
	}
	return &pattern, nil
}

// filterRelations 按模式过滤表或视图。省略 schema 时排除系统 schema；显式
// 指定时只匹配该 schema，包括系统 schema。
func filterRelations(items []db.RelationInfo, reference meta.Reference, driver config.Driver) []db.RelationInfo {
	filtered := make([]db.RelationInfo, 0, len(items))
	for _, item := range items {
		if reference.Schema == nil {
			if isSystemSchema(driver, item.Schema) {
				continue
			}
		} else if !reference.Schema.Match(item.Schema) {
			continue
		}
		if !reference.Object.Match(item.Name) {
			continue
		}
		filtered = append(filtered, item)
	}
	sort.Slice(filtered, func(i, j int) bool {
		if filtered[i].Schema != filtered[j].Schema {
			return filtered[i].Schema < filtered[j].Schema
		}
		return filtered[i].Name < filtered[j].Name
	})
	return filtered
}

// resolveRelation 在关系列表中查找唯一匹配，返回 catalog 中的真实标识符。
// 多个 schema 存在同名对象时要求用户显式指定 schema。
func (s *interactiveSession) resolveRelation(
	ctx context.Context,
	inspector db.Inspector,
	reference meta.Reference,
	kinds []db.RelationKind,
	label string,
	display string,
) (db.RelationInfo, error) {
	matches := make([]db.RelationInfo, 0)
	for _, kind := range kinds {
		items, err := inspector.Relations(ctx, kind)
		if err != nil {
			return db.RelationInfo{}, err
		}
		matches = append(matches, filterRelations(items, reference, s.settings.Driver)...)
	}
	if len(matches) == 0 {
		return db.RelationInfo{}, fmt.Errorf("未找到匹配的%s：%s", label, display)
	}
	if len(matches) > 1 {
		names := make([]string, 0, len(matches))
		for _, match := range matches {
			names = append(names, match.Schema+"."+match.Name)
		}
		sort.Strings(names)
		return db.RelationInfo{}, fmt.Errorf(
			"找到多个匹配的%s：%s。请使用 [schema.]名称 指定其中一个",
			label, strings.Join(names, "、"),
		)
	}
	return matches[0], nil
}

// boolResultValue 把布尔值按统一文本 true/false 写入元命令结果。
func boolResultValue(value bool) db.Value {
	return db.TextValue(strconv.FormatBool(value))
}

// isSystemSchema 判断 schema 是否属于各驱动的系统命名空间。该规则只用于
// 省略 schema 时的默认排除；用户显式指定系统 schema 时仍然可以查询。
func isSystemSchema(driver config.Driver, schema string) bool {
	lower := strings.ToLower(schema)
	switch driver {
	case config.DriverPostgres:
		return lower == "pg_catalog" || lower == "information_schema" ||
			strings.HasPrefix(lower, "pg_toast") || strings.HasPrefix(lower, "pg_temp")
	case config.DriverMySQL, config.DriverMariaDB:
		switch lower {
		case "mysql", "information_schema", "performance_schema", "sys":
			return true
		}
	case config.DriverSQLServer:
		return lower == "sys" || lower == "information_schema"
	case config.DriverSQLite:
		return strings.HasPrefix(lower, "sqlite_")
	case config.DriverOracle:
		if _, ok := oracleSystemSchemas[lower]; ok {
			return true
		}
		return strings.HasPrefix(lower, "apex_") || strings.HasPrefix(lower, "flows_")
	}
	return false
}

// oracleSystemSchemas 是 Oracle 预置系统账号对应的 schema；ALL_TABLES 通常已经
// 过滤掉当前用户无权访问的对象，这里再排除常见预置账号作为兜底。
var oracleSystemSchemas = map[string]struct{}{
	"sys": {}, "system": {}, "outln": {}, "dbsnmp": {}, "appqossys": {},
	"audsys": {}, "audit_admin": {}, "anonymous": {}, "ctxsys": {}, "dvsys": {},
	"dvf": {}, "gsmadmin_internal": {}, "gsmcat": {}, "ggsys": {}, "lbacsys": {},
	"mdsys": {}, "ojvmsys": {}, "olapsys": {}, "orddata": {}, "ordsys": {},
	"oracle_ocm": {}, "remote_scheduler_agent": {}, "si_informtn_schema": {},
	"sysbackup": {}, "sysdg": {}, "syskm": {}, "sysrac": {}, "wmsys": {},
	"xdb": {}, "xs$null": {}, "dbsfwuser": {}, "sys$umf": {}, "public": {},
}
