//go:build linux

package main

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/asc/sax/machine/proto"
)

func decodeRequest(b []byte) (proto.Request, error) {
	var req proto.Request
	if err := json.Unmarshal(b, &req); err != nil {
		return req, fmt.Errorf("bad request: %w", err)
	}
	if len(req.Argv) == 0 {
		return req, errors.New("bad request: empty argv")
	}
	return req, nil
}

func decodeSize(b []byte) (proto.Size, error) {
	var s proto.Size
	err := json.Unmarshal(b, &s)
	return s, err
}
