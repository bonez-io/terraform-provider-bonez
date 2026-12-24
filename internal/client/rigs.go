// Copyright (c) 2026 Bonez and contributors
// SPDX-License-Identifier: MPL-2.0

package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strings"
)

var rigID = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

func ValidRigID(id string) bool { return len(id) <= 63 && rigID.MatchString(id) }

type RigDetail struct {
	ID            string          `json:"id"`
	Spec          json.RawMessage `json:"spec"`
	Builtin       *bool           `json:"builtin"`
	ReadOnly      *bool           `json:"read_only"`
	Ready         *bool           `json:"ready"`
	BlockedModels []string        `json:"blocked_models"`
	ETag          string          `json:"-"`
}

func (c *BoundClient) GetRig(ctx context.Context, id string) (RigDetail, error) {
	return c.rig(ctx, http.MethodGet, id, "", "", false)
}

func (c *BoundClient) ValidateRig(ctx context.Context, id, spec string) (RigDetail, error) {
	return c.rig(ctx, http.MethodPost, id, spec, "", false)
}

func (c *BoundClient) CreateRig(ctx context.Context, id, spec string) (RigDetail, error) {
	return c.rig(ctx, http.MethodPut, id, spec, "", true)
}

func (c *BoundClient) UpdateRig(ctx context.Context, id, spec, etag string) (RigDetail, error) {
	return c.rig(ctx, http.MethodPut, id, spec, etag, false)
}

func (c *BoundClient) DeleteRig(ctx context.Context, id, etag string) error {
	_, err := c.rig(ctx, http.MethodDelete, id, "", etag, false)
	return err
}

func (c *BoundClient) rig(ctx context.Context, method, id, spec, etag string, create bool) (RigDetail, error) {
	var detail RigDetail
	if !ValidRigID(id) {
		return detail, errors.New("invalid rig ID")
	}
	endpoint := c.client.origin + "/api/v1alpha1/rigs/" + id
	if method == http.MethodPost {
		endpoint += "/validate"
	}
	req, err := http.NewRequestWithContext(ctx, method, endpoint, strings.NewReader(spec))
	if err != nil {
		return detail, err
	}
	req.Header.Set("X-Bonez-Expected-Org", c.OrganizationID)
	if spec != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if create {
		req.Header.Set("If-None-Match", "*")
	} else if method == http.MethodPut || method == http.MethodDelete {
		if !quotedTag.MatchString(etag) {
			return detail, errors.New("exact rig ETag required")
		}
		req.Header.Set("If-Match", etag)
	}
	tag, err := c.client.do(req, &detail)
	if err != nil || method == http.MethodDelete {
		return RigDetail{}, err
	}
	if detail.ID != id || detail.ReadOnly == nil || detail.Builtin == nil || detail.Ready == nil || detail.BlockedModels == nil ||
		len(detail.Spec) == 0 || detail.Spec[0] != '{' || (method != http.MethodPost && !quotedTag.MatchString(tag)) {
		return RigDetail{}, errors.New("invalid rig response")
	}
	detail.ETag = tag
	return detail, nil
}

var quotedTag = regexp.MustCompile(`^"[^"\r\n]+"$`)
