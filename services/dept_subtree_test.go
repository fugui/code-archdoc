package services

import (
	"context"
	"testing"

	"code-archdoc/models"
	commonModels "code-common/backend/models"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type deptSubtreeMasterStub struct {
	SharedMasterRepo
	depts []commonModels.Department
	elems []models.ArchitectureElement
	repos []commonModels.Repository
}

func (s *deptSubtreeMasterStub) ListDepartments(context.Context) ([]commonModels.Department, error) {
	return s.depts, nil
}
func (s *deptSubtreeMasterStub) ListAllActiveRepositories(context.Context, *uint) ([]commonModels.Repository, error) {
	return s.repos, nil
}
func (s *deptSubtreeMasterStub) ListAllArchElements(context.Context) ([]models.ArchitectureElement, error) {
	return s.elems, nil
}
func (s *deptSubtreeMasterStub) GetUsersByIDs(context.Context, []uint) (map[uint]commonModels.User, error) {
	return map[uint]commonModels.User{}, nil
}

type deptSubtreeDocStub struct {
	DocumentRepo
}

func (deptSubtreeDocStub) ListByRepos(context.Context, []uint) ([]models.Document, error) {
	return nil, nil
}
func (deptSubtreeDocStub) ListRevisionsByIDs(context.Context, []uint) (map[uint]models.DocumentRevision, error) {
	return map[uint]models.DocumentRevision{}, nil
}

type deptSubtreeSnapStub struct {
	SnapshotRepo
}

func (deptSubtreeSnapStub) ListLatestByRepos(context.Context, []uint) ([]models.RepoSnapshot, error) {
	return nil, nil
}

type deptSubtreeTaskStub struct {
	TaskRepo
}

func (deptSubtreeTaskStub) ListActiveTasksByRepos(context.Context, []uint) ([]models.GenTask, error) {
	return nil, nil
}

type deptSubtreeDriftStub struct {
	DriftRepo
}

func (deptSubtreeDriftStub) ListDriftsByDocIDs(context.Context, []uint) ([]models.DocumentDrift, error) {
	return nil, nil
}
func (deptSubtreeDriftStub) ListRemoteHeadsByRepos(context.Context, []uint) ([]models.RepoRemoteHead, error) {
	return nil, nil
}

func TestRepoService_ListDepartmentsAndArchTreeSubtreeFilter(t *testing.T) {
	rootID := uint(1)
	childID := uint(2)
	otherID := uint(3)

	prodID := uint(10)
	subID := uint(20)
	repoChildID := uint(100)
	repoUnassignedID := uint(101)
	repoOtherID := uint(102)

	master := &deptSubtreeMasterStub{
		depts: []commonModels.Department{
			{ID: rootID, Name: "平台研发部", Level: 0, IDPath: "/1/", DeptPath: "平台研发部"},
			{ID: childID, Name: "基础架构组", ParentID: &rootID, Level: 1, IDPath: "/1/2/", DeptPath: "平台研发部/基础架构组"},
			{ID: otherID, Name: "其他部门", Level: 0, IDPath: "/3/", DeptPath: "其他部门"},
		},
		elems: []models.ArchitectureElement{
			{ID: prodID, Type: "product", Identifier: "PROD", NameCn: "主产品"},
			{ID: subID, Type: "subsystem", ParentID: &prodID, Identifier: "SUB", NameCn: "核心子系统"},
			{ID: 30, Type: "module", ParentID: &subID, Identifier: "MOD_CHILD", NameCn: "子部门模块", RepoID: &repoChildID},
			{ID: 31, Type: "module", ParentID: &subID, Identifier: "MOD_NONE", NameCn: "未分配模块", RepoID: &repoUnassignedID},
			{ID: 32, Type: "module", ParentID: &subID, Identifier: "MOD_OTHER", NameCn: "他部门模块", RepoID: &repoOtherID},
		},
		repos: []commonModels.Repository{
			{ID: repoChildID, Name: "child-repo", DepartmentID: &childID, IsActive: true},
			{ID: repoUnassignedID, Name: "none-repo", DepartmentID: nil, IsActive: true},
			{ID: repoOtherID, Name: "other-repo", DepartmentID: &otherID, IsActive: true},
		},
	}

	svc := &RepoService{
		masterRepo: master,
		docRepo:    deptSubtreeDocStub{},
		snapRepo:   deptSubtreeSnapStub{},
		taskRepo:   deptSubtreeTaskStub{},
		driftRepo:  deptSubtreeDriftStub{},
		rbacSvc:    &RBACService{},
	}

	// 1. ListDepartments 透出树字段
	depts, err := svc.ListDepartments(context.Background())
	require.NoError(t, err)
	require.Len(t, depts, 3)
	assert.Equal(t, "平台研发部/基础架构组", depts[1].DeptPath)
	assert.Equal(t, &rootID, depts[1].ParentID)
	assert.Equal(t, 1, depts[1].Level)

	// 2. GetArchTree 按父部门过滤时，应命中子部门绑定的模块 MOD_CHILD
	adminUser := &commonModels.User{ID: 1, IsAdmin: true}
	resp, err := svc.GetArchTree(context.Background(), adminUser, RepoCoverageFilter{
		DepartmentID: &rootID,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, resp.Summary.TotalModules)
	require.Len(t, resp.Nodes, 1)
	assert.Equal(t, "MOD_CHILD", resp.Nodes[0].Children[0].Children[0].Identifier)

	// 3. GetArchTree 按 0 过滤时，仅命中未分配部门模块 MOD_NONE
	zeroID := uint(0)
	respNone, err := svc.GetArchTree(context.Background(), adminUser, RepoCoverageFilter{
		DepartmentID: &zeroID,
	})
	require.NoError(t, err)
	assert.Equal(t, 1, respNone.Summary.TotalModules)
	require.Len(t, respNone.Nodes, 1)
	assert.Equal(t, "MOD_NONE", respNone.Nodes[0].Children[0].Children[0].Identifier)
}
