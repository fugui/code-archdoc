package security

import (
	"math/rand"
	"strings"
	"testing"
)

func TestMaskAPIKey(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"short", "****"},
		{"1234567", "****"},
		{"sk-test-secret-1234", "sk-****1234"},
		{"sk-test-secret-9999", "sk-****9999"},
		{"token_abcdefgh5678", "****5678"},
	}

	for _, tc := range cases {
		if got := MaskAPIKey(tc.in); got != tc.want {
			t.Errorf("MaskAPIKey(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestSecretRedactorThreeTiers(t *testing.T) {
	redactor := NewSecretRedactor()

	// 1. 第一级：键名黑名单（配置键脱敏与文本键值赋值脱敏）
	val, sensitive, reason := redactor.RedactConfigValue("db_password", "secret123")
	if !sensitive || val != RedactedPlaceholder || reason == "" {
		t.Fatalf("键名黑名单 db_password 应脱敏，实际 val=%q sensitive=%v reason=%q", val, sensitive, reason)
	}

	// 数据库 DSN 保留结构掩码认证段
	dsnVal, dsnSensitive, _ := redactor.RedactConfigValue("database.dsn", "postgres://admin:p@ss@10.0.0.1:5432/orderdb")
	if !dsnSensitive || strings.Contains(dsnVal, "p@ss") || !strings.Contains(dsnVal, "10.0.0.1") {
		t.Fatalf("DSN 脱敏结果不符: val=%q sensitive=%v", dsnVal, dsnSensitive)
	}

	// 2. 第二级 + 第一级文本扫描：PEM 私钥、Token 前缀、URL 内嵌凭据、密码赋值
	sampleText := strings.Join([]string{
		`db_password: "secret123"`,
		`-----BEGIN RSA PRIVATE KEY-----`,
		`MIIEowIBAAKCAQEA7v8s9d0f1g2h3j4k5l6m7n8o9p0q1r2s3t4u5v6w7x8y9z0`,
		`-----END RSA PRIVATE KEY-----`,
		`openai_key = "sk-proj-abcDEF1234567890xyz"`,
		`dsn = "postgres://admin:p@ss@10.0.0.1/db"`,
		`random_secret = "aB9!kL2@mN5#pQ8$rS3%tU6^vW1&xY4*"`,
	}, "\n")

	redacted, findings := redactor.RedactText(sampleText)
	if len(findings) < 4 {
		t.Fatalf("期望至少命中 4 条敏感凭据，实际命中 %d 条: %+v", len(findings), findings)
	}
	for _, leaked := range []string{"secret123", "BEGIN RSA PRIVATE KEY", "sk-proj-abcDEF1234567890xyz", "admin:p@ss@", "aB9!kL2@mN5#pQ8$rS3%tU6^vW1&xY4*"} {
		if strings.Contains(redacted, leaked) {
			t.Errorf("脱敏后文本仍包含敏感明文 %q:\n%s", leaked, redacted)
		}
	}
	for _, f := range findings {
		if strings.Contains(f.MatchedMask, "secret123") || strings.Contains(f.MatchedMask, "sk-proj-abcDEF1234567890xyz") {
			t.Errorf("SecretFinding.MatchedMask 不应包含完整明文: %+v", f)
		}
	}

	// 3. 零误报断言：UUID、40 位 Git SHA、环境变量占位符、常规路径与代码符号
	safeInputs := []string{
		"request_id = 550e8400-e29b-41d4-a716-446655440000",
		"commit_sha = a1b2c3d4e5f6789012345678901234567890abcd",
		"db_password: ${DB_PASSWORD}",
		"api_key: {{OPENAI_API_KEY}}",
		"source_file = src/order/order_service_impl.cpp",
		"fq_symbol = order::OrderService::CalculateDiscountAmount",
	}
	for _, line := range safeInputs {
		out, safeFindings := redactor.RedactText(line)
		if len(safeFindings) != 0 {
			t.Errorf("安全文本不应误报: line=%q findings=%+v", line, safeFindings)
		}
		if out != line {
			t.Errorf("安全文本不应被改写: got=%q want=%q", out, line)
		}
	}

	// 键名在黑名单但值为占位符时，按安全占位符处理或仍识别为敏感键但无泄漏
	placeholderVal, _, _ := redactor.RedactConfigValue("app.timeout_ms", "3000")
	if placeholderVal != "3000" {
		t.Fatalf("非敏感配置键不应被脱敏: %q", placeholderVal)
	}
}

// 工程文档（含历史文档迁移）中常见的高熵非凭据形态不得误报；
// 同时真实凭据、无引号敏感赋值、查询串敏感值与含 @ 密码等边界必须持续拦截。
func TestSecretRedactorEngineeringDocFalsePositives(t *testing.T) {
	redactor := NewSecretRedactor()

	benign := []string{
		"R=R_calibration+0.088391m",
		"CFGOffsetAbs=CFG-defaultCalibrationFactor",
		"DB_OCC.VS_AXIS_CTRL_01.Settings.Em$",
		"VS.A.B.C.PARAM_02#1B",
		"VS.A.B.C.PARAM_02#1B_LONG_SIGNAL",
		"DIAG.Dirt_Diag.LS.SS2LS_DIFF+LS2BF_ENC+BM2COG_COMB.Iter",
		"isPublic=1&subsystemRoot=93&functionModule=136",
		"svc02@buildhost02",
		"svc_deploy02@build-host-02",
		"node01@buildhost01.corp.internal",
		"C_AXIS_left_avg+Percentage_WP_high_threshold*Min",
		"AXIS-m_x2_xAXIS-m_x3_xAXIS-m_y1_yAXIS-m_y2_y",
		"CtrlStateInterfaceMode",
		"SIG_AXIS_01.XMinusPos~SIG_AXIS_08.XPlusPos",
		"IS_ZONE_CTL.AxisRange.Z1..Z100",
		"DEMO-PKG_V100R001C00B*.DC.SUBSYS.SDK.tgz",
		"backup_20261229.tar.gz",
		"deploy-pkg-1.2.3.rpm",
		"service.conf",
		// P2 回归（复合下划线命名 / 全大写工位账号 / 前导点号属性路径 / 短驼峰工程函数）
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
		// 评审补充的工程形态（首尾 & ~ / 缩写前缀 / 末尾类型大写 / 常规赋值与 Title_Case 复合名）
		"&RAIPE_GetDarkSamplingData",
		"IL_SAM_PSD_04.XMinusBackgroundVoltage~",
		"C_LC_vro_middle_avg+Percentage_WP_high_threshold*Min",
		"RHVTPMCE84SensorValue",
		"H22VacuumArSensorValueT",
		"Ar2H2ControlModeValue",
		"FooASendRspBarBaz123",
		"UpdateSystemConfiguration=ResultInfo",
		"isPublic=1&subsystemRoot=93&functionModule=calibration_mode",
		"System_Config_Manager_Build98",
		"Wafer_Stage_Align_Sensor_012345",
		"Task_Manager_Config_V2_Item01",
		"GetTaskStatus=idle_wait_finish_state",
		"TargetModule=motion_planner_service_v1",
	}
	for _, tok := range benign {
		out, findings := redactor.RedactText(tok)
		if len(findings) != 0 || out != tok {
			t.Errorf("工程记号不应误报: tok=%q findings=%+v out=%q", tok, findings, out)
		}
	}

	secrets := []string{
		"aB9kL2mN5pQ8rS3tU6vW1xY4z",
		"Zx9Kq2Lm7Np4Rs8Tv3Wx6Yz1",
		"password=aB9kL2mN5pQ8rS3tU6vW1xY4z",
		"password=Zx9Kq2Lm7Np4Rs8Tv3Wx6Yz1",
		`token: "Zx9Kq2Lm7Np4Rs8Tv3Wx6Yz1"`,
		"user=alice&token=Zx9Kq2Lm7Np4Rs8Tv3Wx6Yz1",
		"user=alice&sig=Zx9Kq2Lm7Np4Rs8Tv3Wx6Yz1",
		"app_key=wJalrXUtnFEMIK7MDENGbPxRfiCYEXAMPLEKEY",
		"wJalrXUtnFEMIK7MDENGbPxRfiCYEXAMPLEKEY",
		"AIzaSyD4kL9mN2pQ5rS8tU1vW3xY6zA0bC2dE4f",
		"SG.xY7zA2bC4dE6fG8h9jK1lM.3nO5pQ7rS9tU1vW3x",
		"xoxb-" + "123456789012-123456789012-AbCdEfGhIjKlMnOp",
		"whsec_9aK2mP5xQ8vL1nR4wT7yZ0bC3dE6fG",
		"K9mP2xQ7vL4nR1wT6yZ3aB8cD5eF0gH=",
		"aB3cD9eF+gH2iJ5kL8mN0pQ",
		"K9mP2xQ7@vL4nR1wT6yZ3aB8c",
		"xY7zA2bC4dE6fG8h9jK1lM3nO5pQ7rS9tU1vW3x",
		"AbCdEfGhIjKlMnOpQrStUvWxYz0123456789",
		"aB3cD9eFgH2iJ5kL8mN0pQrS7tU4vW1xY6z",
		// 评审补充的高熵凭据绕过防线用例
		"app_key=wJalreXUtnFEMIK7MDENGbPxRfiCYEXAMPLEKEY",
		"APP_wJalreXUtnFEMIK7MDENGbPxRfiCYEXAMPLEKEY",
		"KEY_a9z8x7c6v5b4n3m2k1j0h9g8",
		"AbcDefGHIJKLMNOPQRSTUV1234",
		"XyzQwrK7MDENGP8RFICY9EXAMPLEKEY",
		"FooBar7XKQ9MNP2RTW8Z",
		"123AbcDefGHIJKLMNOPQ",
		"ADMIN@k9mp2xq7vl4nr1wt6yz3",
		"MYSECRET@password123456789",
		"SECRET_KEY@myprodpass12345",
		"app_key=abcd123ef456gh7890123456",
		"app_key=k9mP2xQ7vL4nR1wT6yZ3_ABC",
		"app_key=Test1234_a9z8x7c6v5b4n3m2k1",
	}
	for _, line := range secrets {
		_, findings := redactor.RedactText(line)
		if len(findings) == 0 {
			t.Errorf("高熵凭据仍应命中: line=%q", line)
		}
	}
}

// TestSecretRedactorRandomSecretRecall 防止白名单放宽导致随机高熵密钥召回率退化。
func TestSecretRedactorRandomSecretRecall(t *testing.T) {
	redactor := NewSecretRedactor()
	rng := rand.New(rand.NewSource(42))

	const (
		samples     = 1000
		alnumChars  = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789"
		lowerDigits = "abcdefghijklmnopqrstuvwxyz0123456789"
		b64URL      = alnumChars + "_-"
		b64Std      = alnumChars + "+"
	)

	randStr := func(alphabet string, n int) string {
		b := make([]byte, n)
		for i := range b {
			b[i] = alphabet[rng.Intn(len(alphabet))]
		}
		return string(b)
	}

	cases := []struct {
		name      string
		makeToken func() string
		maxBypass float64
	}{
		{"Alnum32", func() string { return randStr(alnumChars, 32) }, 0.01},
		{"Base64URL32", func() string { return randStr(b64URL, 32) }, 0.01},
		{"Base64Pad32", func() string { return randStr(b64Std, 30) + "==" }, 0.0},
		{"KEY_Rand16", func() string { return "KEY_" + randStr(alnumChars, 16) }, 0.04},
		{"KEY_Rand24", func() string { return "KEY_" + randStr(alnumChars, 24) }, 0.01},
		{"KEY_Rand10_Rand10", func() string { return "KEY_" + randStr(alnumChars, 10) + "_" + randStr(alnumChars, 10) }, 0.015},
		{"AppKey_Rand32", func() string { return "app_key=" + randStr(alnumChars, 32) }, 0.005},
		{"UpperUserAtRandHost", func() string { return "ADMIN@" + randStr(lowerDigits, 20) }, 0.0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			detected := 0
			bypassed := 0
			var firstBypass string
			for i := 0; i < samples; i++ {
				tok := tc.makeToken()
				if !redactor.isHighEntropySecret(tok) {
					continue
				}
				detected++
				if redactor.isBenignHighEntropyToken(tok) {
					bypassed++
					if firstBypass == "" {
						firstBypass = tok
					}
				}
			}
			if detected == 0 {
				t.Fatalf("样本中未触发高熵检测")
			}
			rate := float64(bypassed) / float64(detected)
			if rate > tc.maxBypass {
				t.Errorf("%s 高熵白名单误放行率过高: %d/%d (%.2f%% > %.2f%%), 示例=%q",
					tc.name, bypassed, detected, rate*100, tc.maxBypass*100, firstBypass)
			}
		})
	}
}
