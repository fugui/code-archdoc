package gitprovider

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCodeArtsClientFullWorkflowAndCompat(t *testing.T) {
	var lastToken string
	var createdMR bool
	var updatedMR bool
	var notePosted string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lastToken = r.Header.Get("PRIVATE-TOKEN")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v4/projects/101/repository/commits":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":       "deadbeef1234",
				"short_id": "deadbeef",
				"web_url":  "https://codearts.internal/commit/deadbeef",
				"message":  "docs: graduate",
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/projects/101/merge_requests":
			// 模拟 CodeArts {"status":"success","result":[...]} + camelCase 字段
			if !createdMR {
				_ = json.NewEncoder(w).Encode(map[string]any{"status": "success", "result": []any{}})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"status": "success",
				"result": []map[string]any{{
					"id":           9001,
					"iid":          42,
					"title":        "docs: init",
					"state":        "opened",
					"sourceBranch": "archdoc/sync/main",
					"targetBranch": "main",
					"webUrl":       "https://codearts.internal/mr/42",
				}},
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v4/projects/101/merge_requests":
			createdMR = true
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":            9001,
				"iid":           42,
				"title":         "docs: init",
				"state":         "opened",
				"source_branch": "archdoc/sync/main",
				"target_branch": "main",
				"web_url":       "https://codearts.internal/mr/42",
			})
		case r.Method == http.MethodPut && r.URL.Path == "/api/v4/projects/101/merge_requests/42":
			updatedMR = true
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id":            9001,
				"iid":           42,
				"title":         "docs: updated",
				"state":         "opened",
				"source_branch": "archdoc/sync/main",
				"target_branch": "main",
			})
		case r.Method == http.MethodPost && r.URL.Path == "/api/v4/projects/101/merge_requests/42/notes":
			var req struct {
				Body string `json:"body"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			notePosted = req.Body
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 77, "body": req.Body})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/projects/101/merge_requests/42/changes":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"changes": []map[string]string{
					{"new_path": "src/planner/estop.cpp", "old_path": "src/planner/estop.cpp"},
					{"new_path": "proto/bus.proto", "old_path": "proto/bus.proto"},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/v4/projects/999/merge_requests/1/changes":
			w.WriteHeader(http.StatusForbidden)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"error_code": ErrCodeNoWritePermission,
				"error_msg":  "no write permission",
			})
		default:
			http.Error(w, "not found: "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client, err := NewCodeArtsClient(CodeArtsConfig{
		BaseURL: srv.URL,
		Token:   "bot-private-token-xyz",
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. 拒绝直推 main
	if _, err := client.CommitFiles(context.Background(), "101", CommitRequest{
		Branch:        "main",
		CommitMessage: "bad",
		Actions:       []CommitAction{{Action: "create", FilePath: "a.md", Content: "x"}},
	}); err == nil {
		t.Fatal("期望拒绝直推 main 保护分支")
	}

	// 2. 多文件原子提交至机器人分支
	commit, err := client.CommitFiles(context.Background(), "101", CommitRequest{
		Branch:        "archdoc/sync/main",
		StartBranch:   "main",
		CommitMessage: "docs: graduate",
		Actions:       []CommitAction{{Action: "create", FilePath: "docs/architecture.md", Content: "# Arch"}},
	})
	if err != nil || commit.ShortID != "deadbeef" || lastToken != "bot-private-token-xyz" {
		t.Fatalf("CommitFiles 失败: err=%v commit=%+v token=%s", err, commit, lastToken)
	}

	// 3. 首次创建 MR，第二次幂等更新 MR
	mr1, isNew1, err := client.CreateOrUpdateMergeRequest(context.Background(), "101", UpsertMRRequest{
		SourceBranch: "archdoc/sync/main",
		TargetBranch: "main",
		Title:        "docs: init",
	})
	if err != nil || !isNew1 || mr1.IID != 42 {
		t.Fatalf("首次创建 MR 失败: err=%v isNew=%v mr=%+v", err, isNew1, mr1)
	}
	mr2, isNew2, err := client.CreateOrUpdateMergeRequest(context.Background(), "101", UpsertMRRequest{
		SourceBranch: "archdoc/sync/main",
		TargetBranch: "main",
		Title:        "docs: updated",
	})
	if err != nil || isNew2 || !updatedMR || mr2.IID != 42 {
		t.Fatalf("幂等更新 MR 失败: err=%v isNew=%v updated=%v mr=%+v", err, isNew2, updatedMR, mr2)
	}

	// 4. 评论与变更文件列表
	note, err := client.PostMergeRequestNote(context.Background(), "101", 42, "gate ok")
	if err != nil || note.ID != 77 || notePosted != "gate ok" {
		t.Fatalf("PostMergeRequestNote 失败: err=%v note=%+v", err, note)
	}
	files, err := client.ListMergeRequestChangedFiles(context.Background(), "101", 42)
	if err != nil || len(files) != 2 {
		t.Fatalf("ListMergeRequestChangedFiles 失败: err=%v files=%v", err, files)
	}

	// 5. CodeHub 403 CH.00401008 错误识别且不泄漏 Token
	_, err = client.ListMergeRequestChangedFiles(context.Background(), "999", 1)
	if !IsAuthDenied(err) || strings.Contains(err.Error(), "bot-private-token-xyz") {
		t.Fatalf("期望识别 CH.00401008 且不泄漏 Token，实际: %v", err)
	}
}
