package model

import "time"

// SharedMediaInfoLookup is a derived cache, keyed by the whole-file identity.
// Only validated technical fields are retained; never remote paths or user data.
type SharedMediaInfoLookup struct {
	SHA1          string    `gorm:"primaryKey;size:40" json:"sha1"`
	SizeBytes     int64     `gorm:"primaryKey" json:"size_bytes"`
	Status        string    `gorm:"size:16;not null" json:"status"`
	TechnicalJSON string    `gorm:"type:text" json:"-"`
	Error         string    `gorm:"type:text" json:"error,omitempty"`
	CheckedAt     time.Time `json:"checked_at"`
}
