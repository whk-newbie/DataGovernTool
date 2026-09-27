// Package dto 的资产与契约传输对象（02 §4、06 §十~§十九）。
package dto

import (
	"time"

	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/contract"
	"github.com/whk-newbie/data-governance-platform/backend/internal/domain/entity"
)

// AssetCreateRequest 是 POST /api/v1/assets 请求体。
type AssetCreateRequest struct {
	Code           string `json:"code" binding:"required,max=40"`
	Name           string `json:"name" binding:"required,max=200"`
	Category       string `json:"category" binding:"max=50"`
	Description    string `json:"description"`
	BusinessDomain string `json:"business_domain" binding:"max=100"`
}

// AssetUpdateRequest 是 PUT /api/v1/assets/:asset_id 请求体。
type AssetUpdateRequest struct {
	Name           string `json:"name" binding:"required,max=200"`
	Category       string `json:"category" binding:"max=50"`
	Description    string `json:"description"`
	BusinessDomain string `json:"business_domain" binding:"max=100"`
}

// AssetResponse 是资产视图。
type AssetResponse struct {
	AssetID        int64     `json:"asset_id"`
	Code           string    `json:"code"`
	Name           string    `json:"name"`
	Category       string    `json:"category,omitempty"`
	Description    string    `json:"description,omitempty"`
	BusinessDomain string    `json:"business_domain,omitempty"`
	IsSystem       bool      `json:"is_system"`
	CreatedBy      string    `json:"created_by,omitempty"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// ContractSubmitRequest 是 POST /api/v1/assets/:asset_id/contracts 请求体（契约上报）。
type ContractSubmitRequest struct {
	AssetCode      string          `json:"asset_code"`
	AssetName      string          `json:"asset_name" binding:"max=200"`
	AssetCategory  string          `json:"asset_category" binding:"max=50"`
	BusinessDomain string          `json:"business_domain" binding:"max=100"`
	ChangeSummary  string          `json:"change_summary" binding:"max=500"`
	Fields         []ContractField `json:"fields" binding:"required,dive"`
}

// ContractField 是契约字段传输对象（与 contract.Field 同构）。
type ContractField struct {
	FieldCode          string         `json:"field_code" binding:"required,max=100"`
	FieldName          string         `json:"field_name" binding:"max=200"`
	FieldType          string         `json:"field_type" binding:"required,max=50"`
	PhysicalColumnName string         `json:"physical_column_name" binding:"max=100"`
	MaxLength          int            `json:"max_length"`
	PrecisionScale     string         `json:"precision_scale" binding:"max=20"`
	IsNullable         bool           `json:"is_nullable"`
	IsNaturalKey       bool           `json:"is_natural_key"`
	DefaultValue       string         `json:"default_value"`
	ValidationRules    map[string]any `json:"validation_rules"`
	DictionaryCode     string         `json:"dictionary_code" binding:"max=100"`
	SensitivityLevel   string         `json:"sensitivity_level" binding:"max=20"`
	IsIndexed          bool           `json:"is_indexed"`
	IsQCEnabled        bool           `json:"is_qc_enabled"`
	IsExportable       bool           `json:"is_exportable"`
	IsFillable         bool           `json:"is_fillable"`
	FillStrategy       string         `json:"fill_strategy" binding:"max=50"`
	FieldOrder         int            `json:"field_order"`
	Description        string         `json:"description"`
}

// ToContractFields 把传输对象转为领域字段（保持顺序）。
func ToContractFields(request []ContractField) []contract.Field {
	fields := make([]contract.Field, 0, len(request))
	for _, item := range request {
		fields = append(fields, contract.Field{
			FieldCode:          item.FieldCode,
			FieldName:          item.FieldName,
			FieldType:          item.FieldType,
			PhysicalColumnName: item.PhysicalColumnName,
			MaxLength:          item.MaxLength,
			PrecisionScale:     item.PrecisionScale,
			IsNullable:         item.IsNullable,
			IsNaturalKey:       item.IsNaturalKey,
			DefaultValue:       item.DefaultValue,
			ValidationRules:    item.ValidationRules,
			DictionaryCode:     item.DictionaryCode,
			SensitivityLevel:   item.SensitivityLevel,
			IsIndexed:          item.IsIndexed,
			IsQCEnabled:        item.IsQCEnabled,
			IsExportable:       item.IsExportable,
			IsFillable:         item.IsFillable,
			FillStrategy:       item.FillStrategy,
			FieldOrder:         item.FieldOrder,
			Description:        item.Description,
		})
	}
	return fields
}

// ContractResponse 是契约版本视图。
type ContractResponse struct {
	ContractVersionID int64           `json:"contract_version_id"`
	AssetID           int64           `json:"asset_id"`
	AssetCode         string          `json:"asset_code,omitempty"`
	AssetName         string          `json:"asset_name,omitempty"`
	Version           string          `json:"version"`
	Status            string          `json:"status"`
	ChangeSummary     string          `json:"change_summary,omitempty"`
	ChangeGrade       string          `json:"change_grade,omitempty"`
	SubmittedBy       string          `json:"submitted_by,omitempty"`
	ReviewedBy        string          `json:"reviewed_by,omitempty"`
	ReviewComment     string          `json:"review_comment,omitempty"`
	PublishedBy       string          `json:"published_by,omitempty"`
	DeprecatedBy      string          `json:"deprecated_by,omitempty"`
	SubmittedAt       *time.Time      `json:"submitted_at,omitempty"`
	ReviewedAt        *time.Time      `json:"reviewed_at,omitempty"`
	PublishedAt       *time.Time      `json:"published_at,omitempty"`
	DeprecatedAt      *time.Time      `json:"deprecated_at,omitempty"`
	PreviousVersionID *int64          `json:"previous_version_id,omitempty"`
	Fields            []ContractField `json:"fields,omitempty"`
	CreatedAt         time.Time       `json:"created_at"`
	UpdatedAt         time.Time       `json:"updated_at"`
}

// NewAssetResponse 转换资产。
func NewAssetResponse(asset entity.DataAsset) AssetResponse {
	return AssetResponse{
		AssetID:        asset.ID,
		Code:           asset.Code,
		Name:           asset.Name,
		Category:       asset.Category,
		Description:    asset.Description,
		BusinessDomain: asset.BusinessDomain,
		IsSystem:       asset.IsSystem,
		CreatedBy:      asset.CreatedBy,
		CreatedAt:      asset.CreatedAt,
		UpdatedAt:      asset.UpdatedAt,
	}
}

// NewContractResponse 转换契约版本（fields 可为 nil）。
func NewContractResponse(version entity.ContractVersion, fields []contract.Field) ContractResponse {
	response := ContractResponse{
		ContractVersionID: version.ID,
		AssetID:           version.DataAssetID,
		Version:           version.Version,
		Status:            version.Status,
		ChangeSummary:     version.ChangeSummary,
		ChangeGrade:       version.ChangeGrade,
		SubmittedBy:       version.SubmittedBy,
		ReviewedBy:        version.ReviewedBy,
		ReviewComment:     version.ReviewComment,
		PublishedBy:       version.PublishedBy,
		DeprecatedBy:      version.DeprecatedBy,
		SubmittedAt:       version.SubmittedAt,
		ReviewedAt:        version.ReviewedAt,
		PublishedAt:       version.PublishedAt,
		DeprecatedAt:      version.DeprecatedAt,
		PreviousVersionID: version.PreviousVersionID,
		CreatedAt:         version.CreatedAt,
		UpdatedAt:         version.UpdatedAt,
	}
	if fields != nil {
		response.Fields = make([]ContractField, 0, len(fields))
		for _, field := range fields {
			response.Fields = append(response.Fields, ContractField{
				FieldCode:          field.FieldCode,
				FieldName:          field.FieldName,
				FieldType:          field.FieldType,
				PhysicalColumnName: field.PhysicalColumnName,
				MaxLength:          field.MaxLength,
				PrecisionScale:     field.PrecisionScale,
				IsNullable:         field.IsNullable,
				IsNaturalKey:       field.IsNaturalKey,
				DefaultValue:       field.DefaultValue,
				ValidationRules:    field.ValidationRules,
				DictionaryCode:     field.DictionaryCode,
				SensitivityLevel:   field.SensitivityLevel,
				IsIndexed:          field.IsIndexed,
				IsQCEnabled:        field.IsQCEnabled,
				IsExportable:       field.IsExportable,
				IsFillable:         field.IsFillable,
				FillStrategy:       field.FillStrategy,
				FieldOrder:         field.FieldOrder,
				Description:        field.Description,
			})
		}
	}
	return response
}

// NewContractListResponse 转换契约列表项：在契约版本基础上带出所属资产编码/名称，
// 供审批页与跨资产浏览直接展示（避免前端逐条再查资产）。
func NewContractListResponse(version entity.ContractVersion, assetCode, assetName string) ContractResponse {
	response := NewContractResponse(version, nil)
	response.AssetCode = assetCode
	response.AssetName = assetName
	return response
}

// ContractCommentRequest 是 review/approve/reject/deprecate 的通用请求体。
type ContractCommentRequest struct {
	Comment string `json:"comment" binding:"max=500"`
	Reason  string `json:"reason" binding:"max=500"`
}

// TenantBindingRequest 是 POST /api/v1/tenant-assets/:asset_id/bind 请求体。
type TenantBindingRequest struct {
	TenantID          int64 `json:"tenant_id" binding:"required"`
	ContractVersionID int64 `json:"contract_version_id" binding:"required"`
	Enabled           bool  `json:"enabled"`
}

// VerifyFieldsRequest 是 POST /api/v1/assets/:asset_id/verify-fields 请求体。
type VerifyFieldsRequest struct {
	TenantID       int64    `json:"tenant_id" binding:"required"`
	RequiredFields []string `json:"required_fields" binding:"required,min=1"`
}

// DDLPlanResponse 是发布时的 DDL 计划视图（供界面展示与人工复核）。
type DDLPlanResponse struct {
	AssetCode  string   `json:"asset_code"`
	TableName  string   `json:"table_name"`
	IsNewTable bool     `json:"is_new_table"`
	Statements []string `json:"statements"`
	Note       string   `json:"note,omitempty"`
}

// NewDDLPlanResponse 转换 DDL 计划（nil 安全）。
func NewDDLPlanResponse(plan *contract.DDLPlan) *DDLPlanResponse {
	if plan == nil {
		return nil
	}
	// 空计划返回空数组而非 null，避免前端需要额外判空分支。
	statements := plan.Statements
	if statements == nil {
		statements = []string{}
	}
	return &DDLPlanResponse{
		AssetCode:  plan.AssetCode,
		TableName:  plan.Table,
		IsNewTable: plan.IsNewTable,
		Statements: statements,
		Note:       plan.Note,
	}
}

// SchemaChangesResponse 是变更集视图。
type SchemaChangesResponse struct {
	IsInitial bool                         `json:"is_initial"`
	Added     []ContractField              `json:"added"`
	Removed   []ContractField              `json:"removed"`
	Modified  []contract.FieldModification `json:"modified"`
	Renamed   []contract.FieldRename       `json:"renamed"`
}
