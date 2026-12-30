package frontmatter

import (
	"strings"
	"testing"
)

func lintOne(t *testing.T, rel, content string) []LintIssue {
	t.Helper()
	return LintMarkdownDoc(rel, content, LintOptions{})
}

func hasRule(issues []LintIssue, ruleID string) bool {
	for _, iss := range issues {
		if iss.RuleID == ruleID {
			return true
		}
	}
	return false
}

func TestEnumExtensionsImportedGroupStandard(t *testing.T) {
	// imported / group / standard 是 archdocs 扩展提案枚举，必须被 linter 接受
	doc := `---
id: "doc://prod-a/ctrl/groups/grp01-batch-control/overview"
layer: "group"
subsystem: "ctrl"
doc_kind: "architecture"
status: "imported"
owner: "TODO-GRP01负责人"
---

# GRP01 概览

正文。
`
	if issues := lintOne(t, "groups/grp01/overview.md", doc); len(issues) != 0 {
		t.Fatalf("扩展枚举应合法，实际 issues=%+v", issues)
	}

	standard := `---
id: "doc://sys/standards/foo"
layer: "system"
subsystem: "global"
doc_kind: "standard"
status: "draft"
owner: "TODO-平台效率团队"
---

# 规范
`
	if issues := lintOne(t, "standards/foo.md", standard); len(issues) != 0 {
		t.Fatalf("doc_kind=standard 应合法，实际 issues=%+v", issues)
	}

	// 非法枚举仍须报错
	bad := `---
id: "doc://prod-a/ctrl/docs/bad"
layer: "planet"
subsystem: "ctrl"
doc_kind: "memo"
status: "wip"
owner: "x"
---

# Bad
`
	issues := lintOne(t, "docs/bad.md", bad)
	for _, rule := range []string{"frontmatter_invalid_layer", "frontmatter_invalid_doc_kind", "frontmatter_invalid_status"} {
		if !hasRule(issues, rule) {
			t.Fatalf("期望命中 %s，实际 issues=%+v", rule, issues)
		}
	}
}

func TestDirIndexReadmeAllowedWithoutFrontmatter(t *testing.T) {
	// 目录索引 README.md 允许无 Frontmatter
	for _, rel := range []string{"docs/runbooks/README.md", "groups/README.md", "standards/coding/README.md", "README.md"} {
		if issues := lintOne(t, rel, "# 索引\n\n- 说明\n"); hasRule(issues, "frontmatter_missing") {
			t.Fatalf("%s 为目录索引，不应报 frontmatter_missing: %+v", rel, issues)
		}
	}
	// 普通文档缺失 Frontmatter 仍须报错
	if issues := lintOne(t, "docs/architecture.md", "# 架构\n"); !hasRule(issues, "frontmatter_missing") {
		t.Fatalf("普通文档缺少 Frontmatter 应报错，实际 issues=%+v", issues)
	}
}

func TestManagedDocPathsCoverFourLevelTreeDirs(t *testing.T) {
	managed := []string{
		"AGENTS.md",
		"docs/overview.md",
		"architecture/product-overview.md",
		"adr/0001-x.md",
		"docs/sub2/feature/x.md",
		"groups/grp01-batch-control/overview.md",
		"groups/grp01-batch-control/docs/eds/batch-control.md",
		"standards/docs-as-code.md",
		"standards/coding/cpp-coding-standard.md",
		"contracts/event-code-segments.md",
		"subsystems/motion/planner/feature/design.md",
		"products/prod-a.md",
		"glossary/software-interface-terms.md",
		"modules/order/docs/architecture.md",
	}
	for _, p := range managed {
		if !IsManagedDocPath(p) {
			t.Errorf("期望受管: %s", p)
		}
	}
	unmanaged := []string{
		"README.md",
		"templates/adr-template.md",
		"templates/frontmatter-snippet.yaml",
		"frontend/src/App.tsx",
		"docs/assets/diagram.png",
		"../outside.md",
	}
	for _, p := range unmanaged {
		if IsManagedDocPath(p) {
			t.Errorf("期望不受管: %s", p)
		}
	}
}

const validDocPrefix = `---
id: "doc://prod-a/ctrl/docs/test"
layer: "subsystem"
subsystem: "ctrl"
doc_kind: "architecture"
status: "draft"
owner: "tester"
---

# 测试文档

`

func TestMermaidGateAcceptsMultiLineBlocksAndErNotation(t *testing.T) {
	cases := map[string]string{
		"classDiagram-brace-block":       "```mermaid\nclassDiagram\n    class ITF_CORE_SCHED[\"ITF\"] {\n        <<Interface>>\n    }\n    SCHED ..> ITF_CORE_SCHED\n```\n",
		"stateDiagram-v2-nested-block":   "```mermaid\nstateDiagram-v2\n    state \"PROCESS JOB\" as PJ {\n        [*] --> POOLED\n        state ACTIVE {\n            RUNNING\n        }\n    }\n```\n",
		"erDiagram-cardinality-braces":   "```mermaid\nerDiagram\n    JOB_GROUP ||--o{ JOB_ITEM : \"包含\"\n    JOB_ITEM ||--o{ LAYOUT : \"包含\"\n```\n",
		"sequenceDiagram-break-in-loop":  "```mermaid\nsequenceDiagram\n    participant A\n    participant B\n    loop 清理任务\n        A->>B: 1: 清理\n        break 清理任务 [结果!=success]\n            A->>B: 2: 交换\n        end\n    end\n```\n",
		"sequenceDiagram-bare-critical":  "```mermaid\nsequenceDiagram\n    par 第一阶段\n        critical\n            A->>B: 1: 使能\n        end\n        critical\n            A->>B: 2: 使能\n        end\n    end\n```\n",
		"sequenceDiagram-brace-literals": "```mermaid\nsequenceDiagram\n    A->>B: GetCacheKey(objectKey={jobId, itemNo}, [output]ObjectInfo)\n    Note over A: data/{user}/subconfig/\n```\n",
		"gantt":                          "```mermaid\ngantt\n    title 批队列时序\n    dateFormat YYYY-MM-DD\n    section Job 1\n    处理中 :a3, after a2, 26d\n    已完成 :a5, after a4, 60d\n```\n",
		"xychart-beta":                   "```mermaid\nxychart-beta\n    title \"响应曲线\"\n    x-axis [\"低载\", \"中载\", \"高载\"]\n    y-axis \"延迟\" 0 --> 100\n    line [78, 45, 30]\n```\n",
	}
	for name, md := range cases {
		if issues := lintOne(t, "docs/ok.md", validDocPrefix+md); len(issues) != 0 {
			t.Errorf("%s 应通过 Mermaid 门禁，实际 issues=%+v", name, issues)
		}
	}
}

func TestMermaidGateStillRejectsRealErrors(t *testing.T) {
	cases := map[string]string{
		"unclosed-class-block":  "```mermaid\nclassDiagram\n    class Foo {\n        <<Interface>>\n```\n",
		"flow-unclosed-bracket": "```mermaid\nflowchart TD\n    A[未闭合节点 --> B[正常节点]\n```\n",
		"sequence-extra-end":    "```mermaid\nsequenceDiagram\n    A->>B: hi\n    end\n```\n",
		"unclosed-subgraph":     "```mermaid\nflowchart TD\n    subgraph S1\n        A --> B\n```\n",
		"disallowed-pie":        "```mermaid\npie\n    \"a\": 1\n```\n",
		"unclosed-quote":        "```mermaid\nflowchart TD\n    A[\"未闭合引号] --> B\n```\n",
	}
	for name, md := range cases {
		issues := lintOne(t, "docs/bad.md", validDocPrefix+md)
		found := false
		for _, iss := range issues {
			if strings.HasPrefix(iss.RuleID, "mermaid_") && iss.Severity == SeverityError {
				found = true
			}
		}
		if !found {
			t.Errorf("%s 应被 Mermaid 门禁拦截，实际 issues=%+v", name, issues)
		}
	}
}

func TestSecretHighEntropyFalsePositivesExcluded(t *testing.T) {
	safe := []string{
		"[接口管理](https://portal.example.com/APP%20SW/APIMT/interfaceManage/MOD01?isPublic=1&subsystemRoot=75&functionModule=2849)",
		"[文档](https://docs.example.com/detaildocs?oid=DC%3Awt.doc.WTDocument%3AG30729218_KTHX0ZH)",
		"T1->>T1: GetTaskSubStatus=STATUS_MIN",
		"GetCacheKey(objectName=ME_SVC_ResultInfo_Job_Item_Cycle, objectKey=[jobId])",
		"SvcImpl->>Pub: CtrlFinishM2EStateInfoPublish",
		"| File_name | calib_correction_CFG_178_range3.xml |",
		"JobStatusTransferServiceMsg_pb2.py",
		"| 设备全名 | P_BUILDNODE-T67.corp.example.com |",
		"if(!opcuaClientDevelopmentFramework.GetWorkStatus())",
		// P1 实测误报（工程标识符 / 比较表达式 / 数学公式 / 通配文件名）
		"| SIGAMP | SIGAMP_DAMP_OFFLINE_X_Transmissibility.2Hz | 减振器离线传递率_X_2Hz |",
		"| SIGDYN | SIGDYN_DFT_CTL_INTERFACE_RING_X_AccPSD100Hz | 接口加速度频谱80分位值 |",
		"opt queueState==QS_QUEUE_STATE_PRODUCTION_ENABLED && queueMode==QS_QUEUE_MODE_TEST",
		"opt (job.m_controlMode==CTRL_MODE_AUTO_BATCH && job.m_itemNo < job.m_batchSize)",
		"alt 选用扫描捕获 scanCaptureType==SCAN_CAPTURE",
		"顶层以 $AssociateAlarmType=AlarmWith32Bits 标识告警类型",
		"DPI 名称统一前缀为 CTL_SENSOR_IF_BUSIF.PosLowLevel*Dof",
		"**SvcJobBatchAllFinishEvent：**",
		"执行器能力范围文件定义：CFGActuatorRanges_v0.1",
		"RefWindowValuetotalStepPerfLen−1=LeftRefWindowValuetotalStepPerfLen−1+EDtarget∗nktotalStepPerfLen",
		"DEMO-PKG_V100R001C00B*.DC.SUBSYS.SDK.tar.gz:MOD",
		// P2 实测误报（工程表达式 / 点号修饰符 / 查询串 / 终端提示符 / 扩展文件名）
		"R=R_calibration+0.088391m",
		"CFGOffsetAbs=CFG-defaultCalibrationFactor",
		"DB_OCC.VS_AXIS_CTRL_01.Settings.Em$",
		"VS.A.B.C.PARAM_02#1B_LONG_SIGNAL",
		"DIAG.Dirt_Diag.LS.SS2LS_DIFF+LS2BF_ENC+BM2COG_COMB.Iter",
		"isPublic=1&subsystemRoot=93&functionModule=136",
		"svc_deploy02@build-host-02",
		"C_AXIS_left_avg+Percentage_WP_high_threshold*Min",
		"SIG_AXIS_01.XMinusPos~SIG_AXIS_08.XPlusPos",
		"IS_ZONE_CTL.AxisRange.Z1..Z100",
		"DEMO-PKG_V100R001C00B*.DC.SUBSYS.SDK.tgz",
		"POMHLSD_GetLaserRealPower4adaptive",
		"RME_SN_LA_MOT_X1_Trig2cmdCntFstWire",
		"SPM_WSIF_IF_PHASE_E_DRIVER_EXPOSURE_ifDriver_ifCecSwitch_xNRef2",
		"RME_LIR_LA_MOT_Y2_OCDetectStatus0x00",
		"CWSDFSN@canpheds13790",
		".t1EndEncValueOutOfRangeHappenLower",
		"CFKrDeviationAbs=CFKr-defaultKrCalibrationFactor",
		"Sim2_EIPLTSensor_ReadMiscData",
		"1Lot-5Wafers-3Cycles-DualChuck",
		"Lot12.Wafer3.Cycle4.Image5.Exposure66",
		"S_Fiducial_NORMAL2_UV_3840",
		".collision.aurNoWaferSuTop1.zLowerLimit",
		"UpdateSystemConfiguration=ResultInfo",
		"System_Config_Manager_Build98",
		"&RAIPE_GetDarkSamplingData",
		"IL_SAM_PSD_04.XMinusBackgroundVoltage~",
		"RHVTPMCE84SensorValue",
	}
	for _, line := range safe {
		issues := lintOne(t, "docs/safe.md", "# ok\n\n"+line+"\n")
		for _, iss := range issues {
			if strings.HasPrefix(iss.RuleID, "secret_") {
				t.Errorf("不应误报凭据: line=%q issue=%+v", line, iss)
			}
		}
	}

	// 真实凭据仍须拦截
	danger := []string{
		"api_key = \"sk-proj-abcDEF1234567890xyz\"",
		"db_password: \"SuperSecret99\"",
		"postgres://admin:superpass123@10.0.0.5:5432/prod",
		"-----BEGIN RSA PRIVATE KEY-----",
		"k = \"aB9!kL2@mN5#pQ8$rS3%tU6^vW1&xY4*\"",
		"password=Zx9Kq2Lm7Np4Rs8Tv3Wx6Yz1",
		"user=alice&token=Zx9Kq2Lm7Np4Rs8Tv3Wx6Yz1",
		"user=alice&sig=Zx9Kq2Lm7Np4Rs8Tv3Wx6Yz1",
		"SG.xY7zA2bC4dE6fG8h9jK1lM.3nO5pQ7rS9tU1vW3x",
		"K9mP2xQ7vL4nR1wT6yZ3aB8cD5eF0gH=",
		"K9mP2xQ7@vL4nR1wT6yZ3aB8c",
		"app_key=wJalrXUtnFEMIK7MDENGbPxRfiCYEXAMPLEKEY",
		"xY7zA2bC4dE6fG8h9jK1lM3nO5pQ7rS9tU1vW3x",
		"app_key=wJalreXUtnFEMIK7MDENGbPxRfiCYEXAMPLEKEY",
		"AbcDefGHIJKLMNOPQRSTUV1234",
		"ADMIN@k9mp2xq7vl4nr1wt6yz3",
		"MYSECRET@password123456789",
	}
	for _, line := range danger {
		issues := lintOne(t, "docs/danger.md", "# x\n\n"+line+"\n")
		found := false
		for _, iss := range issues {
			if strings.HasPrefix(iss.RuleID, "secret_") {
				found = true
			}
		}
		if !found {
			t.Errorf("应拦截真实凭据: line=%q issues=%+v", line, issues)
		}
	}
}
