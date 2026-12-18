package service

import "context"

// This optional capability is separate from the request-path cache interface.
type StickyBindingAdmin interface {
	ScanStickyBindings(context.Context, StickyBindingFilter) (StickyBindingPage, error)
	DetachStickyBindings(context.Context, StickyBindingFilter) (StickyBindingPage, error)
}

type StickyBindingFilter struct {
	Cursor    uint64
	GroupID   *int64
	AccountID int64
	Session   string
}

type StickyBinding struct {
	Session   string `json:"session"`
	GroupID   int64  `json:"group_id"`
	AccountID int64  `json:"account_id"`
	Kind      string `json:"kind"`
	TTL       int64  `json:"ttl_seconds"`
}

type StickyBindingPage struct {
	Items    []StickyBinding `json:"items"`
	Next     string          `json:"next"`
	Detached int             `json:"detached"`
}
