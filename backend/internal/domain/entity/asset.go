// Package entity 的资产与契约实体（02 §4、06 §十~§十九）。
package entity

import "time"

// 契约状态机（06 §十一，唯一权威定义）。
const (
	// ContractSubmitted：Agent/用户新上报，待解析（可撤回）。
	ContractSubmitted = "submitted"
	// ContractDraft：草稿契约——不触发 DDL、不影响线上。
	ContractDraft = "draft"
	// ContractReview：评审中（Major 变更必须经 owner 审批）。
	ContractReview = "review"
	// ContractPublished：已发布——DDL 已应用，版本不可变（C-1）。
	ContractPublished = "published"
	// ContractDeprecated：已停用——不再接受新批次绑定，存量批次照旧。
	ContractDeprecated = "deprecated"
)

// DataAsset 是数据资产（02 §4.1）。
type DataAsset struct {
	ID             int64
	Code           string
	Name           string
	Category       string
	Description    string
	BusinessDomain string
	IsSystem       bool
	CreatedBy      string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// ContractVersion 是数据契约版本及其生命周期元数据（02 §4.2 + 000010）。
type ContractVersion struct {
	ID            int64
	DataAssetID   int64
	Version       string
	Status        string
	ChangeSummary string
	ChangeGrade   string

	SubmittedBy   string
	SubmittedAt   *time.Time
	ReviewedBy    string
	ReviewedAt    *time.Time
	ReviewComment string

	PublishedAt *time.Time
	PublishedBy string

	DeprecatedAt *time.Time
	DeprecatedBy string

	PreviousVersionID *int64
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// IsPublished 判断契约是否处于已发布状态。
func (c ContractVersion) IsPublished() bool { return c.Status == ContractPublished }

// IsMutable 判断契约是否仍可修改（published 不可变，仅安全补丁例外）。
func (c ContractVersion) IsMutable() bool {
	return c.Status == ContractSubmitted || c.Status == ContractDraft || c.Status == ContractReview
}

// ContractStatusUpdate 是契约状态变更参数。
type ContractStatusUpdate struct {
	ID            int64
	Status        string
	ChangeSummary string
	ReviewedBy    string
	ReviewComment string
	// Actor 是本次动作执行人（published_by/deprecated_by）。
	Actor string
}

// TenantAssetBinding 是租户与契约版本的绑定（02 §4.8、06 §13.1）。
type TenantAssetBinding struct {
	ID                int64
	TenantID          int64
	DataAssetID       int64
	ContractVersionID int64
	IsEnabled         bool
}
