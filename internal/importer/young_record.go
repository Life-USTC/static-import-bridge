package importer

import "time"

// activityRow projects the writable YoungEvent columns from the pinned
// Server schema. Server owns createdAt and the generated series parent.
type activityRow struct {
	ID                     int64      `gorm:"column:id;primaryKey"`
	YoungID                string     `gorm:"column:youngId"`
	Name                   string     `gorm:"column:name"`
	Category               *string    `gorm:"column:category"`
	Department             *string    `gorm:"column:department"`
	Organizer              *string    `gorm:"column:organizer"`
	OrganizerID            *string    `gorm:"column:organizerId"`
	Status                 *string    `gorm:"column:status"`
	ActivityStatusCode     *string    `gorm:"column:activityStatusCode"`
	SignupStatusCode       *string    `gorm:"column:signupStatusCode"`
	RequiresSignup         *bool      `gorm:"column:requiresSignup"`
	Location               *string    `gorm:"column:location"`
	ImageURL               *string    `gorm:"column:imageUrl"`
	Hours                  *float64   `gorm:"column:hours"`
	Capacity               *int64     `gorm:"column:capacity"`
	AppliedCount           *int64     `gorm:"column:appliedCount"`
	StartAt                *time.Time `gorm:"column:startAt"`
	EndAt                  *time.Time `gorm:"column:endAt"`
	ApplyStartAt           *time.Time `gorm:"column:applyStartAt"`
	ApplyEndAt             *time.Time `gorm:"column:applyEndAt"`
	IsActive               bool       `gorm:"column:isActive"`
	SourceMissing          bool       `gorm:"column:sourceMissing"`
	LastSeenAt             *time.Time `gorm:"column:lastSeenAt"`
	RawJSON                string     `gorm:"column:rawJson;type:jsonb"`
	Description            *string    `gorm:"column:description"`
	ParticipationNotes     *string    `gorm:"column:participationNotes"`
	ActivityLevel          *string    `gorm:"column:activityLevel"`
	Module                 *string    `gorm:"column:module"`
	Form                   *string    `gorm:"column:form"`
	Grades                 *string    `gorm:"column:grades"`
	Sponsor                *string    `gorm:"column:sponsor"`
	ContactName            *string    `gorm:"column:contactName"`
	ContactTel             *string    `gorm:"column:contactTel"`
	Duration               *float64   `gorm:"column:duration"`
	ServiceHour            *float64   `gorm:"column:serviceHour"`
	SumHours               *float64   `gorm:"column:sumHours"`
	SumPersons             *int64     `gorm:"column:sumPersons"`
	PartakeNum             *int64     `gorm:"column:partakeNum"`
	FavCount               *int64     `gorm:"column:favCount"`
	LimitNum               *int64     `gorm:"column:limitNum"`
	CreatedAtUpstream      *time.Time `gorm:"column:createdAtUpstream"`
	AuditedAt              *time.Time `gorm:"column:auditedAt"`
	UpdatedAtUpstream      *time.Time `gorm:"column:updatedAtUpstream"`
	Places                 []venue    `gorm:"column:places;type:jsonb;serializer:json"`
	CategoryCode           *string    `gorm:"column:categoryCode"`
	ModuleCode             *string    `gorm:"column:moduleCode"`
	FormCode               *string    `gorm:"column:formCode"`
	ActivityLevelCode      *string    `gorm:"column:activityLevelCode"`
	DepartmentID           *string    `gorm:"column:departmentId"`
	UpstreamOrganizerIDs   TextArray  `gorm:"column:upstreamOrganizerIds;type:text[]"`
	UpstreamSponsorIDs     TextArray  `gorm:"column:upstreamSponsorIds;type:text[]"`
	TagIDs                 TextArray  `gorm:"column:tagIds;type:text[]"`
	SignupScopeCode        *string    `gorm:"column:signupScopeCode"`
	SignupDepartmentIDs    TextArray  `gorm:"column:signupDepartmentIds;type:text[]"`
	RequiresSignupInfo     *bool      `gorm:"column:requiresSignupInfo"`
	AllowedAttachmentTypes TextArray  `gorm:"column:allowedAttachmentTypes;type:text[]"`
	IsOnline               *bool      `gorm:"column:isOnline"`
	OnlineMeetingInfo      *string    `gorm:"column:onlineMeetingInfo"`
	ExternalSponsor        *string    `gorm:"column:externalSponsor"`
}

func (activityRow) TableName() string { return "YoungEvent" }

type venue struct {
	Name   *string `json:"placeInfo,omitempty"`
	Starts *string `json:"placeSt,omitempty"`
	Ends   *string `json:"placeEt,omitempty"`
}

// A missing role carries no evidence. Only a complete list authorizes
// removing earlier memberships which are absent from this generation.
type membership struct {
	IDs      []string
	Complete bool
}
type activity struct {
	activityRow
	roles map[string]*membership
}
