package main

import (
	"context"
	"strings"
	"testing"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/mcp"
	"code-common/backend/testdb"
)

func TestMCPIndexStoreBackendEndToEnd(t *testing.T) {
	db := testdb.SetupIsolatedDB(t, config.ModuleKey)
	pgvec, err := models.SetupIndexSchema(db)
	if err != nil {
		t.Fatalf("SetupIndexSchema 失败: %v", err)
	}
	store := models.NewIndexStore(db, pgvec)
	ctx := context.Background()

	if err := store.ReplaceRepoSnapshot(ctx, "svc-demo", "c1",
		[]models.IndexDocument{{
			LogicalID: "doc://demo/arch", FilePath: "docs/architecture.md",
			Layer: "service", Subsystem: "demo", DocKind: "architecture", Status: "active", Title: "Demo 架构",
			ContentMD: "实时任务周期 1ms。",
		}},
		[]models.IndexChunk{{
			LogicalID: "doc://demo/arch", SectionID: "sec-1", HeadingPath: "Demo 架构",
			Content: "实时任务周期 1ms。",
		}},
		[]models.GraphNode{{NodeID: "doc://demo/arch", NodeType: "doc", Name: "Demo 架构"}},
		[]models.GraphEdge{{FromNodeID: "doc://demo/arch", ToNodeID: "contract://proto/demo.Svc", EdgeType: "depends_on"}},
	); err != nil {
		t.Fatal(err)
	}

	backend := &indexStoreBackend{store: store}
	sRes, err := backend.SearchArchitecture(ctx, mcp.SearchRequest{Query: "1ms", TopK: 5})
	if err != nil || len(sRes.Hits) != 1 {
		t.Fatalf("SearchArchitecture 异常: err=%v res=%+v", err, sRes)
	}
	tRes, err := backend.TraceImpact(ctx, mcp.TraceImpactRequest{TargetID: "doc://demo/arch", Direction: "downstream", MaxHops: 2})
	if err != nil || len(tRes.Edges) != 1 {
		t.Fatalf("TraceImpact 异常: err=%v res=%+v", err, tRes)
	}
	rRes, err := backend.ReadDoc(ctx, mcp.ReadDocRequest{ID: "doc://demo/arch"})
	if err != nil || !strings.Contains(rRes.Content, "1ms") {
		t.Fatalf("ReadDoc 异常: err=%v res=%+v", err, rRes)
	}
}
