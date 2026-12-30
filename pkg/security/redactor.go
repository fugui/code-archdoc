package security

import (
	"math"
	"regexp"
	"strings"
	"unicode"
)

const (
	RedactedPlaceholder            = "[REDACTED]"
	RedactedHighEntropyPlaceholder = "[REDACTED_HIGH_ENTROPY]"
)

// Finding 描述一次凭据/高熵敏感信息扫描命中结果（MatchedMask 严禁包含完整明文）。
type Finding struct {
	RuleID      string `json:"rule_id"`      // key_blacklist | pem_private_key | token_prefix | url_credential | high_entropy
	MatchedMask string `json:"matched_mask"` // 仅记录脱敏摘要片段
	LineOffset  int    `json:"line_offset"`  // 1-based 行号
	Severity    string `json:"severity"`     // 固定 "blocker"
}

// SecretRedactor 实现三级敏感凭据检测与预脱敏管线（供 L1 Code IR 与独立 Verifier 共用）。
type SecretRedactor struct {
	sensitiveKeyTokens []string
	entropyThreshold   float64
	minEntropyLen      int
}

var (
	rePEMBlock = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`)
	rePEMLine  = regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----`)

	reURLCred = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)([^:@/\s"']+):([^@/\s"']+)@`)

	reTokenPrefix = regexp.MustCompile(`\b(?:sk-[A-Za-z0-9_-]{8,}|ghp_[A-Za-z0-9]{16,}|glpat-[A-Za-z0-9_-]{12,}|AKIA[0-9A-Z]{16}|eyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}(?:\.[A-Za-z0-9_-]+)?)\b`)

	reKeyValueSecret = regexp.MustCompile(`(?i)\b([a-z0-9_.-]*(?:password|passwd|pwd|secret|token|api_?key|access_key|private_key|credential|auth_header|bearer|cookie|jwt_secret)[a-z0-9_.-]*)\b(\s*[:=]\s*)(["'])([^"'\r\n]{4,})(["'])`)

	reCandidateToken = regexp.MustCompile(`[A-Za-z0-9_!@#$%^&*+=~.-]{20,}`)
	// URL 字面量范围：URL 查询参数/路径片段中的高熵串（oid=、isPublic=1&...、页面 ID 等）不是凭据，跳过高熵检测
	reURLSpan = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s)\]"'>]+`)

	reUUID        = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	reGitSHA      = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
	reSHA256Hex   = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
	rePlaceholder = regexp.MustCompile(`^(\$\{[A-Za-z0-9_.-]+\}|\{\{[A-Za-z0-9_.-]+\}\}|<[A-Za-z0-9_.-]+>|\$[A-Z][A-Z0-9_]+)$`)

	// 误报排除用的形态匹配（详见 isBenignHighEntropyToken）
	reFileLike      = regexp.MustCompile(`(?i)^[A-Za-z0-9_.\-*]+\.(xml|xlsx|xls|docx|doc|py|pyi|cc|cpp|cxx|h|hpp|json|yaml|yml|md|txt|log|csv|proto|html|htm|css|js|ts|tsx|sh|bat|ps1|so|dll|exe|zip|tar|gz|tgz|bz2|xz|rpm|deb|apk|jar|ini|conf|cfg|toml|sql|patch|diff|bak|png|jpe?g|gif|svg|pdf|pb2|go|java|rb)$`)
	reHostnameLike  = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_-]*(\.[A-Za-z0-9_-]+)*\.[A-Za-z]{2,10}$`)
	reUserAtHost    = regexp.MustCompile(`^[a-z_][a-z0-9_.-]{0,31}@[a-z0-9][a-z0-9_-]*(\.[a-z0-9_-]+)*$`)
	reUpperUser     = regexp.MustCompile(`^[A-Z]{2,20}(_[A-Z]{1,12})?$`)
	reHostSubLabel  = regexp.MustCompile(`^[a-z]{2,16}[0-9]{0,6}$`)
	reHostNumLabel  = regexp.MustCompile(`^[0-9]{1,4}$`)
	reQueryString   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.]*=[A-Za-z0-9_.%+-]*(&[A-Za-z_][A-Za-z0-9_.]*=[A-Za-z0-9_.%+-]*)+$`)
	reKeyValuePair  = regexp.MustCompile(`^\$?([A-Za-z_][A-Za-z0-9_.$-]*)(==|=)([A-Za-z0-9_.-]+)$`)
	reNumericUnit   = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([a-z]{0,2}[A-Z][a-z]{0,3}|[a-z]{1,4}|[A-Z]{1,3})?$`)
	reAllUpperNum   = regexp.MustCompile(`^[A-Z0-9]+$`)
	reAllLowerNum   = regexp.MustCompile(`^[a-z0-9]+$`)
	reShortHashTag  = regexp.MustCompile(`^([A-Z0-9]{1,6}|[a-z0-9]{1,6})$`)
	reExprOperators = regexp.MustCompile(`[=+~&*]`)

	knownNumericUnits = []string{"Hz", "kHz", "MHz", "GHz", "ms", "us", "ns", "dB", "mm", "cm", "km", "Bits", "Bit", "Dof"}
)

// NewSecretRedactor 构建默认三级凭据脱敏扫描器。
func NewSecretRedactor() *SecretRedactor {
	return &SecretRedactor{
		sensitiveKeyTokens: []string{
			"password", "passwd", "pwd", "secret", "token",
			"api_key", "apikey", "access_key", "private_key",
			"credential", "auth_header", "bearer", "cookie",
			"jwt_secret", "dsn", "connection_string",
		},
		entropyThreshold: 4.2,
		minEntropyLen:    20,
	}
}

// IsSensitiveKey 判断配置键名是否命中第一级黑名单。
func (r *SecretRedactor) IsSensitiveKey(keyPath string) bool {
	lower := strings.ToLower(strings.TrimSpace(keyPath))
	if lower == "" {
		return false
	}
	for _, tok := range r.sensitiveKeyTokens {
		if strings.Contains(lower, tok) {
			return true
		}
	}
	return false
}

// RedactConfigValue 对单个配置项的键值执行三级预脱敏。
func (r *SecretRedactor) RedactConfigValue(keyPath, value string) (safeValue string, isSensitive bool, reason string) {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" || isSafePlaceholder(trimmed) {
		return value, r.IsSensitiveKey(keyPath), ""
	}

	// 数据库连接串特殊处理：保留协议与主机结构，掩码认证段
	if reURLCred.MatchString(value) {
		return reURLCred.ReplaceAllString(value, "${1}***:***@"), true, "url_credential"
	}

	if r.IsSensitiveKey(keyPath) {
		return RedactedPlaceholder, true, "key_blacklist"
	}

	redacted, findings := r.RedactText(value)
	if len(findings) > 0 {
		return redacted, true, findings[0].RuleID
	}
	return value, false, ""
}

// RedactText 对任意文本（源码片段、注释、Markdown 正文）执行三级脱敏并返回命中清单。
func (r *SecretRedactor) RedactText(input string) (string, []Finding) {
	if input == "" {
		return "", nil
	}

	var findings []Finding
	text := input

	// 1. 多行 PEM 私钥块扫描与脱敏
	if locs := rePEMBlock.FindAllStringIndex(text, -1); len(locs) > 0 {
		for _, loc := range locs {
			lineNo := 1 + strings.Count(text[:loc[0]], "\n")
			findings = append(findings, Finding{
				RuleID:      "pem_private_key",
				MatchedMask: "-----BEGIN *** PRIVATE KEY-----",
				LineOffset:  lineNo,
				Severity:    "blocker",
			})
		}
		text = rePEMBlock.ReplaceAllString(text, RedactedPlaceholder)
	}

	lines := strings.Split(text, "\n")
	for idx, line := range lines {
		lineNo := idx + 1
		updated := line

		// 1b. 单行残留 PEM 头检测
		if rePEMLine.MatchString(updated) {
			findings = append(findings, Finding{
				RuleID:      "pem_private_key",
				MatchedMask: "-----BEGIN *** PRIVATE KEY-----",
				LineOffset:  lineNo,
				Severity:    "blocker",
			})
			updated = rePEMLine.ReplaceAllString(updated, RedactedPlaceholder)
		}

		// 2a. URL 内嵌凭据（postgres://user:pass@host/db；跳过已脱敏的 ***:*** 或占位符）
		updated = reURLCred.ReplaceAllStringFunc(updated, func(match string) string {
			sub := reURLCred.FindStringSubmatch(match)
			if len(sub) < 4 {
				return match
			}
			scheme, userPart, passPart := sub[1], sub[2], sub[3]
			if (userPart == "***" && passPart == "***") ||
				(isSafePlaceholder(userPart) && isSafePlaceholder(passPart)) ||
				passPart == RedactedPlaceholder {
				return match
			}
			findings = append(findings, Finding{
				RuleID:      "url_credential",
				MatchedMask: "://***:***@",
				LineOffset:  lineNo,
				Severity:    "blocker",
			})
			return scheme + "***:***@"
		})

		// 2b. 平台 Token 前缀（sk- / ghp_ / glpat- / AKIA / JWT）
		updated = reTokenPrefix.ReplaceAllStringFunc(updated, func(match string) string {
			findings = append(findings, Finding{
				RuleID:      "token_prefix",
				MatchedMask: maskSnippet(match),
				LineOffset:  lineNo,
				Severity:    "blocker",
			})
			return RedactedPlaceholder
		})

		// 2c. 键名黑名单赋值模式（db_password: "secret123"）
		updated = reKeyValueSecret.ReplaceAllStringFunc(updated, func(match string) string {
			sub := reKeyValueSecret.FindStringSubmatch(match)
			if len(sub) < 6 {
				return match
			}
			keyName, sep, openQ, val, closeQ := sub[1], sub[2], sub[3], sub[4], sub[5]
			if val == RedactedPlaceholder || val == RedactedHighEntropyPlaceholder || isSafePlaceholder(val) || strings.Contains(val, "***:***@") {
				return match
			}
			findings = append(findings, Finding{
				RuleID:      "key_blacklist",
				MatchedMask: keyName + "=***",
				LineOffset:  lineNo,
				Severity:    "blocker",
			})
			return keyName + sep + openQ + RedactedPlaceholder + closeQ
		})

		// 3. Shannon 高熵字符串检测（H >= 4.2, len >= 20, 混合字符集, 排除 UUID/Git SHA/占位符/路径/代码符号）
		urlSpans := reURLSpan.FindAllStringIndex(updated, -1)
		updated = r.redactHighEntropyTokens(updated, urlSpans, lineNo, &findings)

		lines[idx] = updated
	}

	return strings.Join(lines, "\n"), findings
}

// redactHighEntropyTokens 对单行文本做高熵 token 检测与脱敏；URL 字面量范围内的 token 直接跳过。
func (r *SecretRedactor) redactHighEntropyTokens(line string, urlSpans [][]int, lineNo int, findings *[]Finding) string {
	locs := reCandidateToken.FindAllStringIndex(line, -1)
	if len(locs) == 0 {
		return line
	}
	var b strings.Builder
	last := 0
	for _, loc := range locs {
		start, end := loc[0], loc[1]
		tok := line[start:end]
		if tok == RedactedPlaceholder || tok == RedactedHighEntropyPlaceholder {
			continue
		}
		if spanContains(urlSpans, start, end) {
			continue
		}
		if !r.isHighEntropySecret(tok) || r.isBenignHighEntropyToken(tok) {
			continue
		}
		*findings = append(*findings, Finding{
			RuleID:      "high_entropy",
			MatchedMask: maskSnippet(tok),
			LineOffset:  lineNo,
			Severity:    "blocker",
		})
		b.WriteString(line[last:start])
		b.WriteString(RedactedHighEntropyPlaceholder)
		last = end
	}
	if last == 0 {
		return line
	}
	b.WriteString(line[last:])
	return b.String()
}

func spanContains(spans [][]int, start, end int) bool {
	for _, sp := range spans {
		if start >= sp[0] && end <= sp[1] {
			return true
		}
	}
	return false
}

// isBenignHighEntropyToken 排除工程文档中常见的高熵非凭据形态（降低对代码/链接/文件名/工程公式的误报），
// 同时保持严格的敏感键名与语法边界，防止随机密钥/Base64/Token 借由白名单绕过：
//   - 文件名（含 *.tar.gz 等通配写法，须在 Trim("*") 之前匹配）与主机名
//   - 非敏感键名且参数值非高熵的查询串（如 isPublic=1&subsystemRoot=93&functionModule=136）
//   - 非敏感键名且右值为工程词元/布尔字面量/数值单位的赋值或比较（如 GetTaskSubStatus=STATUS_MIN、CFKrDeviationAbs=CFKr-defaultKrCalibrationFactor）
//   - 终端/窗口标题 user@host（小写用户名或全大写工位账号 + 结构化小写主机名，拒绝敏感词与随机数字混杂密码）
//   - 首尾带引用/范围符号 & ~ 的工程标识符或表达式（如 &RAIPE_GetDarkSamplingData、IL_SAM_PSD_04.XMinusBackgroundVoltage~）
//   - 点号/通配/下划线/连字符工程标识符（如 DB_OCC.VS_AXIS_CTRL_01.Settings.Em$、POMHLSD_GetLaserRealPower4adaptive）
//   - 中缀工程表达式（如 R=R_calibration+0.088391m、C_AXIS_left_avg+Percentage_WP_high_threshold*Min；拒绝尾部 Base64 "=" 与敏感左值）
//   - 独立结构化驼峰标识符（如 CtrlFinishM2EStateInfoPublish；容忍 Markdown 粗体 `**` 包裹）
func (r *SecretRedactor) isBenignHighEntropyToken(tok string) bool {
	if reFileLike.MatchString(tok) || reHostnameLike.MatchString(tok) {
		return true
	}
	trimmed := strings.Trim(tok, "*")
	if trimmed == "" {
		return false
	}

	// 查询串：命中格式后直接给出结论，避免敏感键或高熵值 fall-through 到后续规则
	if reQueryString.MatchString(trimmed) {
		for _, kv := range strings.Split(trimmed, "&") {
			k, v, ok := strings.Cut(kv, "=")
			if !ok {
				return false
			}
			if r.IsSensitiveKey(k) {
				return false
			}
			if r.isHighEntropySecret(v) {
				return false
			}
			if len(v) >= 12 && !isBooleanLiteral(v) && !reNumericUnit.MatchString(v) && !isEngineeringCompoundSegment(v, false) {
				return false
			}
		}
		return true
	}

	// 单键值赋值/比较：敏感键或非工程右值直接拦截，绝不 fall-through
	if m := reKeyValuePair.FindStringSubmatch(trimmed); len(m) >= 4 {
		k, v := m[1], m[3]
		if r.IsSensitiveKey(k) {
			return false
		}
		if isBooleanLiteral(v) || reNumericUnit.MatchString(v) {
			return true
		}
		hasDot := strings.Contains(v, ".")
		segs := splitNonEmpty(v, func(ch rune) bool { return ch == '.' })
		if len(segs) == 0 {
			return false
		}
		for _, seg := range segs {
			if !isEngineeringCompoundSegment(seg, hasDot) {
				return false
			}
		}
		return true
	}

	if reUserAtHost.MatchString(trimmed) || r.isUpperUserAtHost(trimmed) {
		return true
	}
	// 引用/范围残留的首尾 & ~（如 &RAIPE_GetDarkSamplingData、IL_SAM_PSD_04.XMinusBackgroundVoltage~）：
	// 仅当去掉残留后的主体仍是完整工程标识符/表达式时才放行。
	if edge := strings.Trim(trimmed, "&~"); edge != "" && edge != trimmed {
		if isDottedEngineeringIdentifier(edge) || r.isEngineeringExpressionToken(edge) {
			return true
		}
	}
	if isDottedEngineeringIdentifier(trimmed) {
		return true
	}
	if r.isEngineeringExpressionToken(trimmed) {
		return true
	}
	if !hasSpecialSecretChar(trimmed) && isStructuredCamelIdentifier(trimmed, false) {
		return true
	}
	return false
}

// isUpperUserAtHost 判断全大写工位账号 + 结构化小写主机名（如 CWSDFSN@canpheds13790）。
// 拒绝含敏感词（如 MYSECRET / password）或主机名中随机穿插数字的密码形态（如 ADMIN@k9mp2xq7vl4nr1wt6yz3）。
func (r *SecretRedactor) isUpperUserAtHost(tok string) bool {
	user, host, ok := strings.Cut(tok, "@")
	if !ok || strings.Contains(host, "@") {
		return false
	}
	if !reUpperUser.MatchString(user) || r.IsSensitiveKey(user) || r.IsSensitiveKey(host) {
		return false
	}
	labels := strings.Split(host, ".")
	if len(labels) == 0 || len(labels) > 5 {
		return false
	}
	for _, label := range labels {
		if label == "" {
			return false
		}
		subs := strings.Split(label, "-")
		hasAlphaSub := false
		for _, sub := range subs {
			if reHostSubLabel.MatchString(sub) {
				hasAlphaSub = true
				continue
			}
			if hasAlphaSub && reHostNumLabel.MatchString(sub) {
				continue
			}
			return false
		}
		if !hasAlphaSub {
			return false
		}
	}
	return true
}

// isEngineeringExpressionToken 判断 token 是否为以 = + ~ & * 连接的中缀工程表达式。
// 拒绝尾部 Base64 padding "=" 与任何敏感键左值；每个操作数都必须是合法工程词元、布尔字面量或数值带单位。
func (r *SecretRedactor) isEngineeringExpressionToken(tok string) bool {
	if strings.HasSuffix(tok, "=") {
		return false
	}
	if !reExprOperators.MatchString(tok) {
		return false
	}
	if strings.ContainsAny(tok, "!@%^()[]{}<>:;,?'\"|\\/") {
		return false
	}
	if strings.Contains(tok, "=") {
		for _, chunk := range strings.Split(tok, "&") {
			if lhs, _, ok := strings.Cut(chunk, "="); ok {
				lhs = strings.TrimLeft(lhs, "$")
				if r.IsSensitiveKey(lhs) {
					return false
				}
			}
		}
	}
	pieces := splitNonEmpty(tok, func(ch rune) bool {
		return ch == '=' || ch == '+' || ch == '~' || ch == '&' || ch == '*'
	})
	if len(pieces) < 2 {
		return false
	}
	for _, pc := range pieces {
		p := strings.TrimLeft(pc, "$")
		if p == "" {
			continue
		}
		if isBooleanLiteral(p) || reNumericUnit.MatchString(p) {
			continue
		}
		hasDot := strings.Contains(p, ".")
		segs := splitNonEmpty(p, func(ch rune) bool { return ch == '.' })
		if len(segs) == 0 {
			return false
		}
		for _, seg := range segs {
			if !isEngineeringCompoundSegment(seg, hasDot) {
				return false
			}
		}
	}
	return true
}

// isDottedEngineeringIdentifier 判断点号/通配/下划线/连字符分隔的工程标识符。
// 单纯连续字母数字串不在此列（由独立结构化驼峰判定处理）。
func isDottedEngineeringIdentifier(tok string) bool {
	if strings.HasPrefix(tok, "!") {
		tok = tok[1:]
	}
	if tok == "" {
		return false
	}
	if strings.ContainsAny(tok, "!@%^()[]{}<>:;,?'\"|\\/+~&*=") {
		return false
	}
	hasDot := strings.Contains(tok, ".")
	if !hasDot && !strings.ContainsAny(tok, "*_-") {
		return false
	}
	segs := splitNonEmpty(tok, func(ch rune) bool { return ch == '.' || ch == '*' })
	if len(segs) == 0 {
		return false
	}
	for _, seg := range segs {
		if !isEngineeringCompoundSegment(seg, hasDot) {
			return false
		}
	}
	return true
}

// isEngineeringCompoundSegment 判断可含 _ / - 的分段是否为合法工程命名；
// 仅在点号限定路径内（allowDecorated=true）允许末尾 "$" 或 "#<shortTag>" 装饰。
func isEngineeringCompoundSegment(seg string, allowDecorated bool) bool {
	if seg == "" {
		return false
	}
	if allowDecorated {
		if strings.HasSuffix(seg, "$") && len(seg) >= 2 {
			seg = seg[:len(seg)-1]
		}
		if base, tag, ok := strings.Cut(seg, "#"); ok {
			if base == "" || !reShortHashTag.MatchString(tag) {
				return false
			}
			seg = base
		}
	}
	parts := splitNonEmpty(seg, func(ch rune) bool { return ch == '_' || ch == '-' })
	if len(parts) == 0 {
		return false
	}
	for _, p := range parts {
		if !isEngineeringLexeme(p) {
			return false
		}
	}
	return true
}

// isBooleanLiteral 判断是否为工程配置中常见的布尔/空值/状态字面量。
func isBooleanLiteral(s string) bool {
	switch strings.ToLower(s) {
	case "true", "false", "null", "nil", "none", "auto", "enable", "disable", "enabled", "disabled", "on", "off", "yes", "no", "default", "init":
		return true
	}
	return false
}

// isCleanMonoCaseLexeme 判断全大写+数字或全小写+数字词元是否为合法工程词元，
// 拒绝长随机穿插数字的密钥片段（如 a9z8x7c6v5b4n3m2k1j0h9g8、A8K9M2P4Q7R1T3V5W6X0Y2Z9）。
func isCleanMonoCaseLexeme(seg string) bool {
	if !reAllUpperNum.MatchString(seg) && !reAllLowerNum.MatchString(seg) {
		return false
	}
	if len(seg) < 16 {
		return true
	}
	digits, transitions := 0, 0
	for i := 0; i < len(seg); i++ {
		isDig := isASCIIDigit(seg[i])
		if isDig {
			digits++
		}
		if i > 0 && isDig != isASCIIDigit(seg[i-1]) {
			transitions++
		}
	}
	if digits == 0 {
		return true
	}
	return transitions <= 2 || digits <= 3
}

// isEngineeringLexeme 判断单个不含分隔符的词元是否为工程词元。
// 长词元（len >= 20）强制走独立严格判定，防止前缀+长随机串借 allowShort 绕过。
func isEngineeringLexeme(seg string) bool {
	if seg == "" {
		return false
	}
	if len(seg) >= 20 {
		return isCleanMonoCaseLexeme(seg) || isStructuredCamelIdentifier(seg, false)
	}
	if reNumericUnit.MatchString(seg) || isCleanMonoCaseLexeme(seg) {
		return true
	}
	return isStructuredCamelIdentifier(seg, true)
}

func isASCIIVowel(b byte) bool {
	switch b {
	case 'a', 'e', 'i', 'o', 'u', 'A', 'E', 'I', 'O', 'U':
		return true
	}
	return false
}

func hasVowelAndLowConsonants(s string) (hasVowel bool, maxCons int) {
	cons := 0
	for i := 0; i < len(s); i++ {
		if isASCIIVowel(s[i]) {
			hasVowel = true
			cons = 0
		} else {
			cons++
			if cons > maxCons {
				maxCons = cons
			}
		}
	}
	return hasVowel, maxCons
}

func isHexByte(b byte) bool {
	return isASCIIDigit(b) || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// isStructuredCamelIdentifier 严格识别 ASCII 字母数字的结构化驼峰/PascalCase 标识符，
// 拒绝随机字母数字串中的单字符高频大小写交替、多大写+单小写混合与低词覆盖率形态。
func isStructuredCamelIdentifier(s string, allowShort bool) bool {
	n := len(s)
	if n == 0 {
		return false
	}
	for i := 0; i < n; i++ {
		if !isASCIIUpper(s[i]) && !isASCIILower(s[i]) && !isASCIIDigit(s[i]) {
			return false
		}
	}
	if allowShort {
		if n == 2 && isASCIIUpper(s[0]) && isASCIILower(s[1]) {
			return true
		}
		if n >= 3 && isASCIILower(s[0]) && allASCIIUpper(s[1:]) {
			return true
		}
		// 短化学/模块前缀（如 CFKr、UVAr：2~5 位大写 + 1 位小写）
		if n >= 3 && n <= 6 && isASCIIUpper(s[0]) && isASCIILower(s[n-1]) && allASCIIUpper(s[:n-1]) {
			return true
		}
	} else if isASCIIDigit(s[0]) {
		// 独立长标识符不允许以数字开头，拒绝 123AbcDefGHIJKLMNOPQ 等形态
		return false
	}

	var (
		i                 int
		realWords         int
		vowelWords        int
		strongWords       int
		wordChars         int
		unitChars         int
		acronymChars      int
		acronymCount      int
		shortCaps         int
		digits            int
		digitToLowerCount int
	)

	recordWord := func(word string, lowerPart string) {
		realWords++
		wordChars += len(word)
		vWord, _ := hasVowelAndLowConsonants(word)
		_, maxCons := hasVowelAndLowConsonants(lowerPart)
		if vWord && maxCons <= 3 {
			vowelWords++
			if len(word) >= 4 {
				strongWords++
			}
		}
	}

	for i < n {
		ch := s[i]
		switch {
		case isASCIILower(ch):
			j := i
			for j < n && isASCIILower(s[j]) {
				j++
			}
			l := j - i
			if i == 0 && l >= 2 {
				recordWord(s[i:j], s[i:j])
				i = j
			} else if i == 0 && l == 1 && j < n {
				// 匈牙利前缀 / 索引前缀：单小写字母后接大写（xNRef2、zLowerLimit）或 1~2 位数字+大写（t1End...）
				if isASCIIUpper(s[j]) {
					i = j
				} else if isASCIIDigit(s[j]) {
					k := j
					for k < n && isASCIIDigit(s[k]) {
						k++
					}
					if k-j <= 2 && k < n && isASCIIUpper(s[k]) {
						digits += k - j
						i = k
					} else {
						return false
					}
				} else {
					return false
				}
			} else {
				return false
			}

		case isASCIIUpper(ch):
			j := i
			for j < n && isASCIIUpper(s[j]) {
				j++
			}
			u := j - i
			k := j
			for k < n && isASCIILower(s[k]) {
				k++
			}
			l := k - j
			if u == 1 {
				switch {
				case l >= 2:
					recordWord(s[i:k], s[j:k])
					i = k
				case l == 1:
					shortCaps++
					if shortCaps > 2 {
						return false
					}
					i = k
				case i+2 < n && isASCIIDigit(s[i+1]) && isASCIIUpper(s[i+2]):
					digits++
					i += 3
				case j == n:
					// 允许独立长标识符或短段末尾带单大写类型后缀（如 ...SensorValueT）
					i = j
				default:
					return false
				}
			} else {
				switch {
				case l >= 2:
					// 多大写+小写词（如 EIPLTSensor、XMinus）：前 u-1 位为缩写前缀，后 1+l 位为词
					acronymCount++
					acronymChars += u - 1
					recordWord(s[j-1:k], s[j:k])
					i = k
				case l == 1:
					return false
				default:
					acronymCount++
					acronymChars += u
					i = j
				}
			}

		case isASCIIDigit(ch):
			// 十六进制字面量（如 OCDetectStatus0x00）：仅在非起始位置识别 0x[0-9a-fA-F]{1,8}
			if i > 0 && ch == '0' && i+2 < n && (s[i+1] == 'x' || s[i+1] == 'X') && isHexByte(s[i+2]) {
				k := i + 2
				for k < n && isHexByte(s[k]) && k-(i+2) < 8 {
					k++
				}
				if k == n || isASCIIUpper(s[k]) {
					unitChars += k - i
					i = k
					continue
				}
			}
			j := i
			for j < n && isASCIIDigit(s[j]) {
				j++
			}
			d := j - i
			if d > 6 {
				return false
			}
			digits += d
			i = j
			if i == n {
				break
			}
			matchedUnit := false
			for _, unit := range knownNumericUnits {
				if strings.HasPrefix(s[i:], unit) {
					endU := i + len(unit)
					if endU == n || isASCIIUpper(s[endU]) || isASCIIDigit(s[endU]) {
						unitChars += d + len(unit)
						i = endU
						matchedUnit = true
						break
					}
				}
			}
			if matchedUnit {
				continue
			}
			if isASCIIUpper(s[i]) {
				continue
			}
			// 工程命名中的"数字+小写词"连接（如 Power4adaptive、Trig2cmdCntFstWire）：
			// 仅允许 1~2 位数字后接长度 ≥3 的小写词，且整词最多出现 1 次，之后须为结尾或大写字母。
			if isASCIILower(s[i]) && d <= 2 && digitToLowerCount == 0 && i > d {
				k := i
				for k < n && isASCIILower(s[k]) {
					k++
				}
				wl := k - i
				if wl >= 3 && (k == n || isASCIIUpper(s[k])) {
					v, maxCons := hasVowelAndLowConsonants(s[i:k])
					if (wl >= 4 && v && maxCons <= 3) || (wl == 3 && (v || allowShort)) {
						digitToLowerCount++
						recordWord(s[i:k], s[i:k])
						i = k
						continue
					}
				}
			}
			return false
		}
	}

	effectiveChars := wordChars + unitChars
	if allowShort {
		if shortCaps == 2 && (realWords < 3 || vowelWords < 2) {
			return false
		}
		if n <= 8 {
			return realWords >= 1 && digits <= 2 && (vowelWords >= 1 || effectiveChars*100 >= n*60)
		}
		// 9..19 字符分段：须具备真实含元音词与明确词覆盖率（允许单段缩写前缀如 EIPLTSensor、AccPSD100Hz）
		if digits > 3 || vowelWords < 1 {
			return false
		}
		if (realWords >= 2 || strongWords >= 1 || unitChars > 0) && effectiveChars*100 >= n*55 {
			return true
		}
		return strongWords >= 1 && acronymCount == 1 && acronymChars <= 6 &&
			effectiveChars*100 >= n*45 && (effectiveChars+acronymChars)*100 >= n*85
	}

	// 独立长标识符 / 长分段（len >= 20）
	if shortCaps == 2 && (realWords < 4 || vowelWords < 3 || wordChars*100 < n*70) {
		return false
	}
	if realWords >= 3 && vowelWords >= 2 && digits <= 3 && effectiveChars*100 >= n*65 {
		return true
	}
	// 缩写前缀 + 两个以上强英文词（如 RHVTPMCE84SensorValue）：严格限制缩写数量/长度并要求 ≥50% 真实词覆盖
	return realWords >= 2 && strongWords >= 2 && digits <= 3 && shortCaps == 0 &&
		acronymCount == 1 && acronymChars <= 10 &&
		effectiveChars*100 >= n*50 && (effectiveChars+acronymChars)*100 >= n*80
}

func splitNonEmpty(s string, sep func(rune) bool) []string {
	raw := strings.FieldsFunc(s, sep)
	if len(raw) == 0 {
		return nil
	}
	return raw
}

func isASCIIUpper(b byte) bool { return b >= 'A' && b <= 'Z' }
func isASCIILower(b byte) bool { return b >= 'a' && b <= 'z' }
func isASCIIDigit(b byte) bool { return b >= '0' && b <= '9' }

func allASCIIUpper(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isASCIIUpper(s[i]) {
			return false
		}
	}
	return len(s) > 0
}

// ScanText 仅扫描返回命中结果（供 Verifier 调用）。
func (r *SecretRedactor) ScanText(input string) []Finding {
	_, findings := r.RedactText(input)
	return findings
}

func (r *SecretRedactor) isHighEntropySecret(tok string) bool {
	if len(tok) < r.minEntropyLen {
		return false
	}
	if isSafePlaceholder(tok) || reUUID.MatchString(tok) || reGitSHA.MatchString(tok) || reSHA256Hex.MatchString(tok) {
		return false
	}
	// 排除纯路径、包名、常见代码标识符（如 OrderService::CalculateDiscountAmount 或 foo.bar.baz）
	if strings.Contains(tok, "/") || strings.Contains(tok, "::") {
		return false
	}
	if strings.Count(tok, ".") >= 2 && !hasDigit(tok) {
		return false
	}
	// 排除不含数字且不含特殊符号的纯英文字母串（如长驼峰标识符或蛇形常量名）
	if !hasDigit(tok) && !hasSpecialSecretChar(tok) {
		return false
	}
	// 要求至少具备 3 类字符（大写、小写、数字、符号中的 3 类）以极大降低误报
	classes := 0
	var hasUpper, hasLower, hasNum, hasSym bool
	for _, ch := range tok {
		switch {
		case unicode.IsUpper(ch):
			hasUpper = true
		case unicode.IsLower(ch):
			hasLower = true
		case unicode.IsDigit(ch):
			hasNum = true
		default:
			if ch != '_' && ch != '-' && ch != '.' {
				hasSym = true
			}
		}
	}
	if hasUpper {
		classes++
	}
	if hasLower {
		classes++
	}
	if hasNum {
		classes++
	}
	if hasSym {
		classes++
	}
	if classes < 3 {
		return false
	}
	return shannonEntropy(tok) >= r.entropyThreshold
}

func shannonEntropy(s string) float64 {
	if len(s) == 0 {
		return 0
	}
	counts := make(map[rune]int, len(s))
	total := 0
	for _, ch := range s {
		counts[ch]++
		total++
	}
	var entropy float64
	fTotal := float64(total)
	for _, c := range counts {
		p := float64(c) / fTotal
		entropy -= p * math.Log2(p)
	}
	return entropy
}

func isSafePlaceholder(val string) bool {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return true
	}
	return rePlaceholder.MatchString(trimmed)
}

func hasDigit(s string) bool {
	for _, ch := range s {
		if unicode.IsDigit(ch) {
			return true
		}
	}
	return false
}

func hasSpecialSecretChar(s string) bool {
	for _, ch := range s {
		if !unicode.IsLetter(ch) && !unicode.IsDigit(ch) && ch != '_' && ch != '-' && ch != '.' {
			return true
		}
	}
	return false
}

func maskSnippet(s string) string {
	if len(s) <= 6 {
		return "****"
	}
	return s[:3] + "***"
}
