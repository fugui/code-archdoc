package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"code-archdoc/config"
	"code-archdoc/models"
	"code-archdoc/pkg/indexer"
	"code-archdoc/pkg/mcp"
	"code-common/backend/gormdb"
	commonVersion "code-common/backend/version"
)

type indexStoreBackend struct {
	store    *models.IndexStore
	embedder indexer.EmbeddingProvider
}

func (b *indexStoreBackend) SearchArchitecture(ctx context.Context, req mcp.SearchRequest) (*mcp.SearchResponse, error) {
	var qVec []float32
	if b.embedder != nil {
		if vecs, err := b.embedder.Embed(ctx, []string{req.Query}); err == nil && len(vecs) == 1 {
			qVec = vecs[0]
		} else if err != nil {
			log.Printf("[code-archdoc-mcp] 提示: 查询向量化失败（降级词法检索）: %v", err)
		}
	}
	hits, expanded, err := b.store.SearchChunksHybrid(ctx, models.IndexSearchFilter{
		Query:       req.Query,
		QueryVector: qVec,
		Release:     req.Release,
		Subsystem:   req.Subsystem,
		Layer:       req.Layer,
		DocKind:     req.DocKind,
		TopK:        req.TopK,
	})
	if err != nil {
		return nil, err
	}
	outHits := make([]mcp.SearchHit, 0, len(hits))
	for _, h := range hits {
		outHits = append(outHits, mcp.SearchHit{
			LogicalID:   h.LogicalID,
			RepoSlug:    h.RepoSlug,
			CommitSHA:   h.CommitSHA,
			Title:       h.Title,
			HeadingPath: h.HeadingPath,
			SectionID:   h.SectionID,
			DocKind:     h.DocKind,
			Subsystem:   h.Subsystem,
			Layer:       h.Layer,
			SILLevel:    h.SILLevel,
			Score:       h.Score,
			Snippet:     h.Snippet,
		})
	}
	return &mcp.SearchResponse{
		Query:         req.Query,
		Release:       req.Release,
		ExpandedTerms: expanded,
		Hits:          outHits,
	}, nil
}

func (b *indexStoreBackend) TraceImpact(ctx context.Context, req mcp.TraceImpactRequest) (*mcp.TraceImpactResponse, error) {
	res, err := b.store.TraceGraphImpact(ctx, models.GraphTraceFilter{
		TargetID:  req.TargetID,
		Release:   req.Release,
		Direction: req.Direction,
		MaxHops:   req.MaxHops,
	})
	if err != nil {
		return nil, err
	}
	nodes := make([]mcp.TraceNode, 0, len(res.Nodes))
	for _, n := range res.Nodes {
		nodes = append(nodes, mcp.TraceNode{
			NodeID:    n.NodeID,
			NodeType:  n.NodeType,
			Name:      n.Name,
			RepoSlug:  n.RepoSlug,
			CommitSHA: n.CommitSHA,
			Layer:     n.Layer,
			Subsystem: n.Subsystem,
			SILLevel:  n.SILLevel,
			FilePath:  n.FilePath,
			Depth:     n.Depth,
		})
	}
	edges := make([]mcp.TraceEdge, 0, len(res.Edges))
	for _, e := range res.Edges {
		edges = append(edges, mcp.TraceEdge{
			FromNodeID: e.FromNodeID,
			ToNodeID:   e.ToNodeID,
			EdgeType:   e.EdgeType,
			Depth:      e.Depth,
		})
	}
	return &mcp.TraceImpactResponse{
		TargetID:  res.TargetID,
		Release:   res.Release,
		Direction: res.Direction,
		MaxHops:   res.MaxHops,
		Nodes:     nodes,
		Edges:     edges,
	}, nil
}

func (b *indexStoreBackend) ReadDoc(ctx context.Context, req mcp.ReadDocRequest) (*mcp.ReadDocResponse, error) {
	doc, err := b.store.GetDocumentByLogicalID(ctx, req.ID, req.Release, req.SectionID)
	if err != nil {
		return nil, err
	}
	return &mcp.ReadDocResponse{
		LogicalID: doc.LogicalID,
		RepoSlug:  doc.RepoSlug,
		CommitSHA: doc.CommitSHA,
		FilePath:  doc.FilePath,
		Title:     doc.Title,
		Layer:     doc.Layer,
		Subsystem: doc.Subsystem,
		DocKind:   doc.DocKind,
		Status:    doc.Status,
		Owner:     doc.Owner,
		SILLevel:  doc.SILLevel,
		DependsOn: doc.DependsOn,
		CodePaths: doc.CodePaths,
		SectionID: doc.SectionID,
		Content:   doc.Content,
	}, nil
}

func main() {
	cfgPath := flag.String("config", "config.yaml", "配置文件路径")
	transport := flag.String("transport", "stdio", "传输模式: stdio | http")
	addr := flag.String("addr", "", "HTTP 模式监听地址（默认取 config.mcp.addr 或 :8101）")
	showVersion := flag.Bool("version", false, "显示版本信息并退出")
	flag.Parse()

	if *showVersion {
		commonVersion.PrintCLI("code-archdoc-mcp")
		return
	}

	if err := config.LoadConfig(*cfgPath); err != nil {
		log.Fatalf("[code-archdoc-mcp] 加载配置失败: %v", err)
	}
	db, err := gormdb.Connect(config.AppConfig.Database, gormdb.Options{ServiceName: "code-archdoc-mcp"})
	if err != nil {
		log.Fatalf("[code-archdoc-mcp] 连接数据库失败: %v", err)
	}
	pgvec, err := models.SetupIndexSchema(db)
	if err != nil {
		log.Fatalf("[code-archdoc-mcp] 初始化索引表失败: %v", err)
	}

	var embedder indexer.EmbeddingProvider
	if config.AppConfig.Embedding.IsEnabled() {
		client, cErr := indexer.NewOpenAIEmbeddingClient(indexer.OpenAIEmbeddingConfig{
			BaseURL:    config.AppConfig.Embedding.BaseURL,
			APIKey:     config.AppConfig.Embedding.APIKey,
			Model:      config.AppConfig.Embedding.Model,
			Dimensions: config.AppConfig.Embedding.Dimensions,
			Timeout:    time.Duration(config.AppConfig.Embedding.TimeoutSeconds) * time.Second,
			BatchSize:  config.AppConfig.Embedding.BatchSize,
		})
		if cErr != nil {
			log.Printf("[code-archdoc-mcp] 警告: Embedding 客户端初始化失败，回退纯词法模式: %v", cErr)
		} else {
			embedder = client
		}
	}

	backend := &indexStoreBackend{
		store:    models.NewIndexStore(db, pgvec),
		embedder: embedder,
	}
	srv := mcp.NewServer(backend, mcp.ServerConfig{
		Version:     commonVersion.Short(),
		DefaultTopK: config.AppConfig.MCP.DefaultTopK,
		MaxHops:     config.AppConfig.MCP.MaxHops,
	})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	switch *transport {
	case "stdio":
		if err := srv.ServeStdio(ctx, os.Stdin, os.Stdout); err != nil {
			log.Fatalf("[code-archdoc-mcp] stdio 运行异常: %v", err)
		}
	case "http":
		listenAddr := *addr
		if listenAddr == "" {
			listenAddr = config.AppConfig.MCP.Addr
		}
		httpSrv := &http.Server{
			Addr:              listenAddr,
			Handler:           srv.HTTPHandler(),
			ReadHeaderTimeout: 10 * time.Second,
		}
		go func() {
			<-ctx.Done()
			shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = httpSrv.Shutdown(shutdownCtx)
		}()
		log.Printf("[code-archdoc-mcp] Streamable HTTP 服务已启动: %s (pgvector=%v)", listenAddr, pgvec)
		if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
			fmt.Fprintf(os.Stderr, "[code-archdoc-mcp] HTTP 服务退出: %v\n", err)
			os.Exit(1)
		}
	default:
		log.Fatalf("[code-archdoc-mcp] 不支持的 transport: %s（允许 stdio|http）", *transport)
	}
}
