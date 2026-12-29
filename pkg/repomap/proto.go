package repomap

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"sort"
	"strings"

	"code-archdoc/pkg/security"

	"github.com/emicklei/proto"
)

// ProtoParseResult 封装单个 .proto 文件的解析结果与诊断信息。
type ProtoParseResult struct {
	Contract    *ProtoFileContract
	Diagnostics []ParseDiagnostic
}

// ParseProtoFile 使用纯 Go AST 解析器提取 .proto 精确契约（零 CGO，100% 精确率）。
// ADR-15 D-1 指纹精度保障：
// - Service 指纹纳入全部有序 RPC 指纹与有序 Options（防 RPC 改名或签名变化漏检）；
// - Message 指纹纳入每字段的 Tag/Name/Type/Repeated/Optional/OneofGroup（防单值改 repeated 或 oneof 变更漏检）；
// - 解析失败时 Contract 为 nil 并记录 Diagnostics，绝不报告为精确已验证。
func ParseProtoFile(ctx context.Context, relPath string, content []byte) (*ProtoParseResult, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	parser := proto.NewParser(bytes.NewReader(content))
	definition, err := parser.Parse()
	if err != nil {
		return &ProtoParseResult{
			Contract: nil,
			Diagnostics: []ParseDiagnostic{{
				FilePath: relPath,
				Message:  fmt.Sprintf("解析 proto 失败: %v", err),
			}},
		}, nil
	}

	redactor := security.NewSecretRedactor()
	totalLines := countLines(content)
	pf := ProtoFileContract{
		FilePath:    relPath,
		Syntax:      "proto2",
		CrosOptions: make(map[string]string),
		Span: SourceSpan{
			FilePath:  relPath,
			LineStart: 1,
			LineEnd:   totalLines,
		},
		ContentFingerprint: fingerprintString(string(content)),
	}

	for _, elem := range definition.Elements {
		switch v := elem.(type) {
		case *proto.Syntax:
			pf.Syntax = v.Value
		case *proto.Package:
			pf.Package = v.Name
		case *proto.Import:
			if imp := strings.TrimSpace(v.Filename); imp != "" {
				pf.Imports = append(pf.Imports, imp)
			}
		case *proto.Option:
			pf.CrosOptions[normalizeProtoOptionName(v.Name)] = formatProtoLiteral(v.Constant)
		}
	}

	for _, elem := range definition.Elements {
		switch v := elem.(type) {
		case *proto.Service:
			pf.Services = append(pf.Services, extractService(redactor, relPath, pf.Package, v))
		case *proto.Message:
			msgs, enums := extractMessageTree(redactor, relPath, pf.Package, "", v)
			pf.Messages = append(pf.Messages, msgs...)
			pf.Enums = append(pf.Enums, enums...)
		case *proto.Enum:
			pf.Enums = append(pf.Enums, extractEnum(redactor, relPath, pf.Package, "", v))
		}
	}

	if len(pf.CrosOptions) == 0 {
		pf.CrosOptions = nil
	}
	sort.Strings(pf.Imports)

	return &ProtoParseResult{Contract: &pf}, nil
}

func extractService(redactor *security.SecretRedactor, filePath, pkg string, svc *proto.Service) ProtoServiceContract {
	fullName := qualifyProtoName(pkg, svc.Name)
	startLine := svc.Position.Line
	endLine := startLine

	svcOpts := make(map[string]string)
	var rpcs []ProtoRPCContract

	for _, child := range svc.Elements {
		switch c := child.(type) {
		case *proto.Option:
			svcOpts[normalizeProtoOptionName(c.Name)] = formatProtoLiteral(c.Constant)
			if c.Position.Line > endLine {
				endLine = c.Position.Line
			}
		case *proto.RPC:
			rpcFact := extractRPC(redactor, filePath, fullName, c)
			rpcs = append(rpcs, rpcFact)
			if rpcFact.Span.LineEnd > endLine {
				endLine = rpcFact.Span.LineEnd
			}
		}
	}

	if len(svcOpts) == 0 {
		svcOpts = nil
	}

	// ADR-15 D-1：Service 指纹纳入全部有序 RPC 指纹与规范排序选项，杜绝 RPC 改名漏检
	var fpBuilder strings.Builder
	fpBuilder.WriteString("service:" + fullName)
	fpBuilder.WriteString("|opts:" + canonicalMapString(svcOpts))
	for _, r := range rpcs {
		fpBuilder.WriteString("|rpc:" + r.MethodName + "=" + r.ContentFingerprint)
	}

	return ProtoServiceContract{
		Name:               svc.Name,
		FullName:           fullName,
		CrosOptions:        svcOpts,
		RPCs:               rpcs,
		Comment:            cleanComment(redactor, svc.Comment),
		Span:               SourceSpan{FilePath: filePath, LineStart: startLine, LineEnd: endLine},
		ContentFingerprint: fingerprintString(fpBuilder.String()),
	}
}

func extractRPC(redactor *security.SecretRedactor, filePath, svcFullName string, rpc *proto.RPC) ProtoRPCContract {
	startLine := rpc.Position.Line
	endLine := startLine
	opts := make(map[string]string)

	for _, opt := range rpc.Options {
		opts[normalizeProtoOptionName(opt.Name)] = formatProtoLiteral(opt.Constant)
		if opt.Position.Line > endLine {
			endLine = opt.Position.Line
		}
	}
	for _, elem := range rpc.Elements {
		if opt, ok := elem.(*proto.Option); ok {
			opts[normalizeProtoOptionName(opt.Name)] = formatProtoLiteral(opt.Constant)
			if opt.Position.Line > endLine {
				endLine = opt.Position.Line
			}
		}
	}

	if len(opts) == 0 {
		opts = nil
	}
	fpInput := fmt.Sprintf("rpc:%s/%s(%v:%s)->(%v:%s)|opts:%s",
		svcFullName, rpc.Name, rpc.StreamsRequest, rpc.RequestType, rpc.StreamsReturns, rpc.ReturnsType, canonicalMapString(opts))

	return ProtoRPCContract{
		MethodName:         rpc.Name,
		RequestType:        rpc.RequestType,
		ResponseType:       rpc.ReturnsType,
		ClientStreaming:    rpc.StreamsRequest,
		ServerStreaming:    rpc.StreamsReturns,
		CrosOptions:        opts,
		Comment:            cleanComment(redactor, rpc.Comment),
		Span:               SourceSpan{FilePath: filePath, LineStart: startLine, LineEnd: endLine},
		ContentFingerprint: fingerprintString(fpInput),
	}
}

func extractMessageTree(redactor *security.SecretRedactor, filePath, pkg, parentPrefix string, msg *proto.Message) ([]ProtoMessageContract, []ProtoEnumContract) {
	localName := msg.Name
	if parentPrefix != "" {
		localName = parentPrefix + "." + msg.Name
	}
	fullName := qualifyProtoName(pkg, localName)
	startLine := msg.Position.Line
	endLine := startLine

	var fields []ProtoFieldContract
	var nestedMsgs []ProtoMessageContract
	var nestedEnums []ProtoEnumContract

	for _, child := range msg.Elements {
		switch c := child.(type) {
		case *proto.NormalField:
			if c.Position.Line > endLine {
				endLine = c.Position.Line
			}
			fields = append(fields, ProtoFieldContract{
				Name:     c.Name,
				Type:     c.Type,
				Tag:      c.Sequence,
				Repeated: c.Repeated,
				Optional: c.Optional,
				Comment:  cleanComment(redactor, c.Comment),
			})
		case *proto.MapField:
			if c.Position.Line > endLine {
				endLine = c.Position.Line
			}
			fields = append(fields, ProtoFieldContract{
				Name:    c.Name,
				Type:    fmt.Sprintf("map<%s,%s>", c.KeyType, c.Type),
				Tag:     c.Sequence,
				Comment: cleanComment(redactor, c.Comment),
			})
		case *proto.Oneof:
			groupName := strings.TrimSpace(c.Name)
			for _, oe := range c.Elements {
				if of, ok := oe.(*proto.OneOfField); ok {
					if of.Position.Line > endLine {
						endLine = of.Position.Line
					}
					fields = append(fields, ProtoFieldContract{
						Name:       of.Name,
						Type:       of.Type,
						Tag:        of.Sequence,
						Optional:   true,
						OneofGroup: groupName,
						Comment:    cleanComment(redactor, of.Comment),
					})
				}
			}
		case *proto.Message:
			cm, ce := extractMessageTree(redactor, filePath, pkg, localName, c)
			nestedMsgs = append(nestedMsgs, cm...)
			nestedEnums = append(nestedEnums, ce...)
		case *proto.Enum:
			nestedEnums = append(nestedEnums, extractEnum(redactor, filePath, pkg, localName, c))
		}
	}

	// ADR-15 D-1：Message 指纹显式纳入 Repeated / Optional / OneofGroup 属性
	var sigBuilder strings.Builder
	sigBuilder.WriteString("message:" + fullName)
	for _, f := range fields {
		sigBuilder.WriteString(fmt.Sprintf("|%d:%s:%s:rep=%t:opt=%t:oneof=%s",
			f.Tag, f.Name, f.Type, f.Repeated, f.Optional, f.OneofGroup))
	}

	cur := ProtoMessageContract{
		Name:               localName,
		FullName:           fullName,
		Fields:             fields,
		Comment:            cleanComment(redactor, msg.Comment),
		Span:               SourceSpan{FilePath: filePath, LineStart: startLine, LineEnd: endLine},
		ContentFingerprint: fingerprintString(sigBuilder.String()),
	}

	outMsgs := append([]ProtoMessageContract{cur}, nestedMsgs...)
	return outMsgs, nestedEnums
}

func extractEnum(redactor *security.SecretRedactor, filePath, pkg, parentPrefix string, en *proto.Enum) ProtoEnumContract {
	localName := en.Name
	if parentPrefix != "" {
		localName = parentPrefix + "." + en.Name
	}
	fullName := qualifyProtoName(pkg, localName)
	startLine := en.Position.Line
	endLine := startLine

	var vals []ProtoEnumValue
	for _, child := range en.Elements {
		if ef, ok := child.(*proto.EnumField); ok {
			if ef.Position.Line > endLine {
				endLine = ef.Position.Line
			}
			vals = append(vals, ProtoEnumValue{
				Name:   ef.Name,
				Number: ef.Integer,
			})
		}
	}

	var sigBuilder strings.Builder
	sigBuilder.WriteString("enum:" + fullName)
	for _, v := range vals {
		sigBuilder.WriteString(fmt.Sprintf("|%s=%d", v.Name, v.Number))
	}

	return ProtoEnumContract{
		Name:               localName,
		FullName:           fullName,
		Values:             vals,
		Comment:            cleanComment(redactor, en.Comment),
		Span:               SourceSpan{FilePath: filePath, LineStart: startLine, LineEnd: endLine},
		ContentFingerprint: fingerprintString(sigBuilder.String()),
	}
}

func cleanComment(redactor *security.SecretRedactor, c *proto.Comment) string {
	if c == nil || len(c.Lines) == 0 {
		return ""
	}
	parts := make([]string, 0, len(c.Lines))
	for _, line := range c.Lines {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			parts = append(parts, trimmed)
		}
	}
	joined := strings.Join(parts, " ")
	safe, _ := redactor.RedactText(joined)
	r := []rune(safe)
	if len(r) > 200 {
		return string(r[:200])
	}
	return safe
}

func normalizeProtoOptionName(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if strings.HasPrefix(trimmed, "(") && strings.HasSuffix(trimmed, ")") {
		trimmed = strings.TrimSpace(trimmed[1 : len(trimmed)-1])
	}
	return trimmed
}

func formatProtoLiteral(lit proto.Literal) string {
	if lit.Source != "" {
		return lit.Source
	}
	if len(lit.OrderedMap) > 0 {
		parts := make([]string, 0, len(lit.OrderedMap))
		for _, item := range lit.OrderedMap {
			if item.Literal != nil {
				parts = append(parts, item.Name+"="+formatProtoLiteral(*item.Literal))
			}
		}
		return "{" + strings.Join(parts, ", ") + "}"
	}
	return ""
}

func canonicalMapString(m map[string]string) string {
	if len(m) == 0 {
		return ""
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+"="+m[k])
	}
	return strings.Join(parts, ",")
}

func qualifyProtoName(pkg, name string) string {
	if pkg == "" {
		return name
	}
	return pkg + "." + name
}

func fingerprintString(s string) string {
	sum := sha256.Sum256([]byte(s))
	return "sha256:" + hex.EncodeToString(sum[:])[:16]
}

func countLines(b []byte) int {
	if len(b) == 0 {
		return 0
	}
	n := bytes.Count(b, []byte{'\n'})
	if b[len(b)-1] != '\n' {
		n++
	}
	return n
}
