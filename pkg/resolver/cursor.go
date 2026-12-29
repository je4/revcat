package resolver

import (
	"encoding/base64"
	"encoding/json/v2"

	emperrors "emperror.dev/errors"
)

// NewCursor constructs a pagination cursor for the given offset and page size.
func NewCursor(from, size int) *cursor {
	return &cursor{
		From: from,
		Size: size,
	}
}

// DecodeCursor parses a Base64-encoded JSON pagination cursor string.
func DecodeCursor(s string) (*cursor, error) {
	cCursor, err := base64.StdEncoding.DecodeString(s)
	if err != nil {
		return nil, emperrors.Wrap(err, "cannot decode cursor")
	}
	c := &cursor{}
	if err := json.Unmarshal(cCursor, c); err != nil {
		return nil, emperrors.Wrap(err, "cannot unmarshal cursor")
	}
	return c, nil
}

type cursor struct {
	From int `json:"from"`
	Size int `json:"size"`
}

// Encode serializes the cursor as a Base64-encoded JSON string.
func (c *cursor) Encode() (string, error) {
	jCursor, err := json.Marshal(c)
	if err != nil {
		return "", emperrors.Wrap(err, "cannot marshal cursor")
	}
	return base64.StdEncoding.EncodeToString(jCursor), nil
}
