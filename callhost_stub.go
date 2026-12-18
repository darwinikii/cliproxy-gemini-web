//go:build !cgo

package main

import (
	"encoding/json"
	"fmt"
)

func callHost(method string, payload any) (json.RawMessage, error) {
	return nil, fmt.Errorf("callHost not available (CGO disabled)")
}
