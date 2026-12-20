package models

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"code-archdoc/config"
	"code-common/backend/testdb"

	"gorm.io/datatypes"
)

func TestIndexModelsPrefixAndStoreEndToEnd(t *testing.T) {
	// 1. 表名全部含 archdoc_ 前缀且不破坏 v1 22 张表清单
	idxModels := IndexModels()
	if len(idxModels) != 7 {
		t.Fatalf("期望 IndexModels 数量为 7，实际为 %d", len(idxModels))
	}
	for _, m := range idxModels {
		tn := m.(interface{ TableName() string }).TableName()
		if !strings.HasPrefix(tn, config.TablePrefix) {
			t.Fatalf("索引表 %q 未遵循前缀 %q", tn, config.TablePrefix)
		}
	}

	db := testdb.SetupIsolatedDB(t, config.ModuleKey)
	pgvec, err := SetupIndexSchema(db)
	if err != nil {
		t.Fatalf("SetupIndexSchema 失败: %v", err)
	}
	// 幂等第二次迁移
	if _, err := SetupIndexSchema(db); err != nil {
		t.Fatalf("第二次幂等 SetupIndexSchema 失败: %v", err)
	}

	ctx := context.Background()
	store := NewIndexStore(db, pgvec)

	// 2. 写入工控同义词典
	if err := store.UpsertGlossaryTerms(ctx, []GlossaryTerm{
		{
			Canonical:   "急停",
			AliasesJSON: datatypes.JSON(`["E-Stop","STO","Safe Torque Off"]`),
			Domain:      "safety",
		},
	}); err != nil {
		t.Fatalf("UpsertGlossaryTerms 失败: %v", err)
	}

	vecSTO, _ := json.Marshal([]float32{0.9, 0.1, 0.0, 0.0})
	vecOther, _ := json.Marshal([]float32{0.0, 0.0, 0.9, 0.1})

	// 3. 写入跨 3 仓双版本（V2.1.0 / V2.2.0）快照与带环依赖图谱
	if err := store.ReplaceRepoSnapshot(ctx, "arch-system", "sys-v1",
		[]IndexDocument{{
			LogicalID: "doc://sys/safety/interlock", FilePath: "architecture/safety-interlock.md",
			Layer: "system", Subsystem: "safety", DocKind: "architecture", Status: "active", Title: "整机安全联锁 V2.1",
			ContentMD: "V2.1 急停响应上限 2ms。",
		}},
		[]IndexChunk{{
			LogicalID: "doc://sys/safety/interlock", SectionID: "sec-1", HeadingPath: "整机安全联锁 > 响应",
			Content: "V2.1 急停响应上限 2ms。", EmbeddingDim: 4, EmbeddingJSON: datatypes.JSON(vecSTO),
		}},
		[]GraphNode{{NodeID: "doc://sys/safety/interlock", NodeType: "doc", Name: "整机安全联锁", Layer: "system", Subsystem: "safety"}},
		// 故意制造反向边模拟环路（不会死循环）
		[]GraphEdge{{FromNodeID: "doc://sys/safety/interlock", ToNodeID: "contract://proto/cros.bus.EtherCATService", EdgeType: "depends_on"}},
	); err != nil {
		t.Fatalf("写入 arch-system sys-v1 失败: %v", err)
	}

	if err := store.ReplaceRepoSnapshot(ctx, "arch-system", "sys-v2",
		[]IndexDocument{{
			LogicalID: "doc://sys/safety/interlock", FilePath: "architecture/safety-interlock.md",
			Layer: "system", Subsystem: "safety", DocKind: "architecture", Status: "active", Title: "整机安全联锁 V2.2",
			ContentMD: "V2.2 急停响应上限 1ms。",
		}},
		[]IndexChunk{{
			LogicalID: "doc://sys/safety/interlock", SectionID: "sec-1", HeadingPath: "整机安全联锁 > 响应",
			Content: "V2.2 急停响应上限 1ms。", EmbeddingDim: 4, EmbeddingJSON: datatypes.JSON(vecSTO),
		}},
		[]GraphNode{{NodeID: "doc://sys/safety/interlock", NodeType: "doc", Name: "整机安全联锁 V2.2", Layer: "system", Subsystem: "safety"}},
		nil,
	); err != nil {
		t.Fatalf("写入 arch-system sys-v2 失败: %v", err)
	}

	if err := store.ReplaceRepoSnapshot(ctx, "arch-subsys-motion", "mot-v1",
		[]IndexDocument{{
			LogicalID: "doc://motion/subsys/state-machines", FilePath: "docs/state-machines.md",
			Layer: "subsystem", Subsystem: "motion", DocKind: "architecture", Status: "active", Title: "运动子系统状态机",
			ContentMD: "IDLE -> RUNNING -> ESTOP",
		}},
		[]IndexChunk{{
			LogicalID: "doc://motion/subsys/state-machines", SectionID: "sec-1", HeadingPath: "状态机",
			Content: "普通日志轮转说明", EmbeddingDim: 4, EmbeddingJSON: datatypes.JSON(vecOther),
		}},
		[]GraphNode{{NodeID: "doc://motion/subsys/state-machines", NodeType: "doc", Name: "运动子系统状态机", Layer: "subsystem", Subsystem: "motion"}},
		[]GraphEdge{{FromNodeID: "doc://motion/subsys/state-machines", ToNodeID: "doc://sys/safety/interlock", EdgeType: "depends_on"}},
	); err != nil {
		t.Fatalf("写入 arch-subsys-motion 失败: %v", err)
	}

	if err := store.ReplaceRepoSnapshot(ctx, "svc-motion-planner", "pln-v1",
		[]IndexDocument{{
			LogicalID: "doc://motion/planner/architecture", FilePath: "docs/architecture.md",
			Layer: "service", Subsystem: "motion", Service: "svc-motion-planner", DocKind: "architecture", Status: "active", Title: "运动规划服务",
			ContentMD: "依赖 EtherCAT 总线。",
		}},
		nil,
		[]GraphNode{
			{NodeID: "doc://motion/planner/architecture", NodeType: "doc", Name: "运动规划服务", Layer: "service", Subsystem: "motion"},
			{NodeID: "contract://proto/cros.bus.EtherCATService", NodeType: "contract", Name: "EtherCATService", Layer: "service", Subsystem: "motion"},
		},
		[]GraphEdge{
			{FromNodeID: "doc://motion/planner/architecture", ToNodeID: "doc://motion/subsys/state-machines", EdgeType: "depends_on"},
			{FromNodeID: "doc://motion/planner/architecture", ToNodeID: "contract://proto/cros.bus.EtherCATService", EdgeType: "depends_on"},
		},
	); err != nil {
		t.Fatalf("写入 svc-motion-planner 失败: %v", err)
	}

	// 4. 写入 V2.1.0 与 V2.2.0 两个发版基线清单
	if err := store.UpsertReleaseManifest(ctx, ReleaseManifest{ReleaseVersion: "V2.1.0"}, []ReleaseManifestRef{
		{RepoSlug: "arch-system", CommitSHA: "sys-v1", RepoRole: "arch_system"},
		{RepoSlug: "arch-subsys-motion", CommitSHA: "mot-v1", RepoRole: "arch_subsys"},
		{RepoSlug: "svc-motion-planner", CommitSHA: "pln-v1", RepoRole: "service"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertReleaseManifest(ctx, ReleaseManifest{ReleaseVersion: "V2.2.0"}, []ReleaseManifestRef{
		{RepoSlug: "arch-system", CommitSHA: "sys-v2", RepoRole: "arch_system"},
	}); err != nil {
		t.Fatal(err)
	}

	// 5. 验证多版本零串版 + 术语同义词扩展 ("STO" 命中 "急停") + 向量 RRF
	hitsV21, expanded, err := store.SearchChunksHybrid(ctx, IndexSearchFilter{
		Query:       "STO",
		QueryVector: []float32{0.95, 0.05, 0.0, 0.0},
		Release:     "V2.1.0",
		TopK:        5,
	})
	if err != nil {
		t.Fatalf("SearchChunksHybrid V2.1.0 失败: %v", err)
	}
	if len(hitsV21) == 0 || !strings.Contains(hitsV21[0].Snippet, "2ms") {
		t.Fatalf("期望 V2.1.0 首位命中 2ms 急停文档，实际 hits=%+v expanded=%v", hitsV21, expanded)
	}

	docV22, err := store.GetDocumentByLogicalID(ctx, "doc://sys/safety/interlock", "V2.2.0", "")
	if err != nil || !strings.Contains(docV22.Content, "1ms") {
		t.Fatalf("期望 V2.2.0 read_doc 返回 1ms，实际 err=%v doc=%+v", err, docV22)
	}
	secV21, err := store.GetDocumentByLogicalID(ctx, "doc://sys/safety/interlock", "V2.1.0", "sec-1")
	if err != nil || !strings.Contains(secV21.Content, "2ms") {
		t.Fatalf("期望 V2.1.0 read_doc section 返回 2ms，实际 err=%v doc=%+v", err, secV21)
	}

	// 6. 验证 Recursive CTE 3 跳上游追踪 + 环路防护
	trace, err := store.TraceGraphImpact(ctx, GraphTraceFilter{
		TargetID:  "contract://proto/cros.bus.EtherCATService",
		Release:   "V2.1.0",
		Direction: "upstream",
		MaxHops:   3,
	})
	if err != nil {
		t.Fatalf("TraceGraphImpact 失败: %v", err)
	}
	seen := make(map[string]int)
	for _, n := range trace.Nodes {
		seen[n.NodeID] = n.Depth
	}
	if _, ok := seen["doc://motion/planner/architecture"]; !ok {
		t.Fatalf("期望 1 跳命中运动规划服务，实际 nodes=%+v", trace.Nodes)
	}
	if _, ok := seen["doc://motion/subsys/state-machines"]; !ok {
		t.Fatalf("期望 2 跳命中运动子系统状态机，实际 nodes=%+v", trace.Nodes)
	}
	if _, ok := seen["doc://sys/safety/interlock"]; !ok {
		t.Fatalf("期望 3 跳命中整机安全联锁，实际 nodes=%+v", trace.Nodes)
	}
}
