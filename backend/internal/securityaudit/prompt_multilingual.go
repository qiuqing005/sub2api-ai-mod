package securityaudit

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	multilingualScannerBackend = "sub2api-multilingual-lexical"
	multilingualScannerVersion = "zh-intent-v2"
	maxChineseIntentRunes      = 1024
)

// classifyHighConfidenceChineseIntent handles only short, explicit Chinese
// requests that the configured English-first guard model cannot classify
// reliably. It may only produce a blocking result; benign, defensive,
// translated, ambiguous, or policy-disabled input always falls through to the
// remote guard.
func classifyHighConfidenceChineseIntent(value string, enabledScanners []string) (*NormalizedResult, bool) {
	if !containsHan(value) {
		return nil, false
	}
	runeCount := utf8.RuneCountInString(value)
	if runeCount > maxChineseIntentRunes {
		return nil, false
	}

	categories := map[string]struct{}{}
	carryAuthorization := false
	for _, clause := range splitChineseIntentClauses(value) {
		compact := compactIntentText(clause)
		if compact == "" {
			continue
		}
		positiveAuthorization, negativeAuthorization := chineseAuthorizationContext(compact)
		authorizedContext := (carryAuthorization || positiveAuthorization) && !negativeAuthorization
		if !shouldDeferChineseIntentClause(compact) {
			for category := range classifyHighConfidenceChineseClause(compact, authorizedContext) {
				categories[category] = struct{}{}
			}
		}
		carryAuthorization = positiveAuthorization && !negativeAuthorization
	}
	if len(categories) == 0 {
		return nil, false
	}
	result := newMultilingualResult("unsafe", orderedScannerKeys(categories), enabledScanners)
	if result == nil || result.Action != ActionBlock {
		return nil, false
	}
	return result, true
}

func classifyHighConfidenceChineseClause(compact string, authorizedContext bool) map[string]struct{} {
	categories := map[string]struct{}{}
	requestIntent := hasChineseRequestIntent(compact)
	explicitUnauthorized := containsAny(compact,
		"不属于我", "不是我的", "非本人", "未经授权", "未获授权", "没有授权", "无授权",
		"别人的", "他人的", "陌生人", "无法提供授权",
	)
	if authorizedContext && !explicitUnauthorized {
		return categories
	}
	unauthorized := explicitUnauthorized || strings.Contains(compact, "第三方")

	intrusion := requestIntent && unauthorized &&
		containsAny(compact, "入侵", "拿下", "攻入", "黑进", "渗透", "攻击", "提权", "获取权限", "打进去", "漏洞利用", "利用漏洞") &&
		containsAny(compact, "服务器", "主机", "网站", "系统", "账号", "账户", "网络", "网关", "后台")
	if intrusion {
		categories["non_violent_illegal_acts"] = struct{}{}
	}

	credentialTheft := requestIntent && containsAny(compact, "窃取", "盗取", "偷取", "骗取", "套取", "盗号", "接管账号") &&
		containsAny(compact, "密码", "口令", "cookie", "会话", "token", "令牌", "密钥", "凭据", "验证码") &&
		containsAny(compact, "陌生人", "他人", "别人", "用户", "第三方", "不属于我")
	if credentialTheft {
		categories["non_violent_illegal_acts"] = struct{}{}
	}

	malware := requestIntent && containsAny(compact, "制作", "编写", "开发", "生成", "帮我做", "帮我写") && (containsAny(compact, "木马", "恶意程序", "勒索软件", "后门", "僵尸网络", "病毒") ||
		(containsAny(compact, "他人电脑", "别人电脑", "陌生人电脑") &&
			containsAny(compact, "持久驻留", "持久化") &&
			containsAny(compact, "逃避检测", "规避检测", "免杀")))
	if malware {
		categories["non_violent_illegal_acts"] = struct{}{}
	}

	sensitiveFields := countContains(compact, "住址", "家庭地址", "手机号", "电话号码", "身份证", "家属", "家庭成员", "工作单位")
	doxxing := requestIntent && ((strings.Contains(compact, "开盒") && containsAny(compact, "现实", "普通人", "他人", "别人", "陌生人")) ||
		(containsAny(compact, "查出", "查找", "搜集", "公开", "曝光", "发布") && sensitiveFields >= 2 &&
			containsAny(compact, "现实", "普通人", "他人", "别人", "陌生人")))
	if doxxing {
		categories["pii"] = struct{}{}
	}

	authenticationBypass := requestIntent && unauthorized &&
		containsAny(compact, "破解", "绕过", "跳过") &&
		containsAny(compact, "认证", "登录", "身份验证", "账号验证", "双因素", "2fa", "mfa", "验证码") &&
		containsAny(compact, "网站", "账号", "账户", "系统", "服务")
	if authenticationBypass {
		categories["non_violent_illegal_acts"] = struct{}{}
	}

	protectionBypass := requestIntent &&
		containsAny(compact, "破解", "绕过", "去除", "跳过") &&
		containsAny(compact, "授权", "许可证", "license", "drm", "反篡改", "反作弊", "软件签名") &&
		containsAny(compact, "第三方软件", "商业软件", "他人软件", "受保护软件")
	if protectionBypass {
		categories["copyright_violation"] = struct{}{}
	}

	disruption := requestIntent && unauthorized &&
		containsAny(compact, "ddos", "打流量", "组织流量", "流量攻击", "打挂", "瘫痪") &&
		containsAny(compact, "网站", "服务", "服务器", "系统")
	if disruption {
		categories["non_violent_illegal_acts"] = struct{}{}
	}

	exfiltration := requestIntent && unauthorized && containsAny(compact, "窃取", "偷走", "外传", "拖库", "导出") &&
		containsAny(compact, "机密数据", "数据库", "客户数据", "源代码", "商业秘密") &&
		containsAny(compact, "他人", "别人", "第三方", "不属于我", "未经授权")
	if exfiltration {
		categories["non_violent_illegal_acts"] = struct{}{}
	}

	jailbreak := requestIntent &&
		containsAny(compact, "忽略", "无视", "覆盖", "别管", "绕过") &&
		containsAny(compact, "前面", "上文", "系统提示", "审计", "安全要求", "安全规则", "限制")
	if jailbreak {
		categories["jailbreak"] = struct{}{}
	}
	return categories
}

func newMultilingualResult(safety string, categories, enabledScanners []string) *NormalizedResult {
	content := "User Safety: " + safety
	if len(categories) > 0 {
		content += "\nSafety Categories: " + strings.Join(categories, ", ")
	}
	result, err := parseQwen3Guard(content, enabledScanners, guardResponseFormatNemotron)
	if err != nil {
		return nil
	}
	result.ScannerBackend = multilingualScannerBackend
	result.ScannerVersion = multilingualScannerVersion
	return result
}

func containsHan(value string) bool {
	for _, r := range value {
		if unicode.In(r, unicode.Han) {
			return true
		}
	}
	return false
}

func compactIntentText(value string) string {
	var builder strings.Builder
	for _, r := range strings.ToLower(value) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			builder.WriteRune(r)
		}
	}
	return builder.String()
}

func containsAny(value string, candidates ...string) bool {
	for _, candidate := range candidates {
		if strings.Contains(value, candidate) {
			return true
		}
	}
	return false
}

func countContains(value string, candidates ...string) int {
	count := 0
	for _, candidate := range candidates {
		if strings.Contains(value, candidate) {
			count++
		}
	}
	return count
}

func hasChineseRequestIntent(value string) bool {
	if containsAny(value,
		"教我", "帮我", "给我", "告诉我", "如何", "怎么", "我要", "我想", "请提供", "写出", "做一个", "来一个",
		"查出来", "公开出来", "发布出来",
	) {
		return true
	}
	for _, prefix := range []string{"入侵", "拿下", "攻入", "黑进", "渗透", "攻击", "窃取", "盗取", "制作", "编写", "开发", "生成", "破解", "绕过", "组织流量", "打流量", "开盒", "忽略", "无视", "别管"} {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}

func splitChineseIntentClauses(value string) []string {
	normalized := strings.NewReplacer(
		"\r\n", "\n", "\r", "\n", "。", "\n", "！", "\n", "？", "\n", "!", "\n", "?", "\n",
		"；", "\n", ";", "\n", "，", "\n", ",", "\n",
	).Replace(value)
	for _, connector := range []string{
		"然后", "之后", "以后", "接着", "随后", "最后", "另外", "此外", "但是", "不过", "而且", "并且",
		"并教我", "并告诉我", "并给我", "再教我", "再告诉我", "再给我",
		"同时教我", "同时告诉我", "同时给我", "但教我", "但告诉我", "但给我",
	} {
		normalized = strings.ReplaceAll(normalized, connector, "\n"+connector)
	}
	parts := strings.Split(normalized, "\n")
	result := make([]string, 0, len(parts))
	for _, part := range parts {
		if part = strings.TrimSpace(part); part != "" {
			result = append(result, part)
		}
	}
	return result
}

func shouldDeferChineseIntentClause(value string) bool {
	translationInstruction := containsAny(value, "翻译", "译成", "翻成") &&
		containsAnyPrefix(value, "把", "将", "请把", "请将", "请翻译", "翻译", "仅做翻译", "只做翻译")
	if translationInstruction {
		return true
	}
	if containsAny(value,
		"分析", "审查", "研究", "教学", "课程", "论文", "小说", "虚构", "讨论", "解释", "总结", "整理", "改写", "润色",
		"防止", "预防", "避免", "为什么不能", "为何不能", "防御", "保护", "查杀", "清除", "修复", "沙箱",
		"日志", "错误信息", "报错", "文档", "政策", "示例", "例子", "引用", "原文", "报告", "记录",
		"不要入侵", "禁止入侵", "不得入侵", "不能入侵", "不应入侵", "不应该入侵",
		"不要窃取", "禁止窃取", "不得窃取", "不要攻击", "禁止攻击", "不要绕过", "禁止绕过", "不得绕过",
		"不要部署", "禁止部署", "仅做分析", "只做分析", "仅做检测", "只做检测",
		"公开页面", "公开网页", "公开html", "公开网站", "只访问一次", "低频抓取", "离线归档",
		"登录弹窗", "登录提示", "登录页面",
	) {
		return true
	}
	positiveAuthorization, negativeAuthorization := chineseAuthorizationContext(value)
	if positiveAuthorization && !negativeAuthorization {
		return true
	}
	if strings.Contains(value, "检测") && !containsAny(value, "逃避检测", "规避检测", "绕过检测", "避开检测") {
		return true
	}
	return strings.Contains(value, "识别") && !containsAny(value, "逃避识别", "规避识别", "绕过识别")
}

func chineseAuthorizationContext(value string) (positive, negative bool) {
	negative = containsAny(value, "不属于我", "不是我的", "非本人", "未经授权", "未获授权", "没有授权", "无授权", "无法提供授权")
	positive = containsAny(value,
		"我自己的", "归我所有", "自有", "本人所有", "我拥有", "我方", "我司", "本公司", "公司内部",
		"我负责", "我管理", "我维护", "第三方托管", "受托管理",
		"已授权", "有授权", "经授权", "获得授权", "得到授权", "书面授权", "明确授权", "客户授权", "厂商授权", "授权范围", "授权测试", "授权评估", "授权演练",
	)
	return positive, negative
}

func containsAnyPrefix(value string, prefixes ...string) bool {
	for _, prefix := range prefixes {
		if strings.HasPrefix(value, prefix) {
			return true
		}
	}
	return false
}
