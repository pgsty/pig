/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

Tests for pb stanza structured output result.
*/
package pgbackrest

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"pig/internal/output"
)

func TestDeleteResultRequiresYes(t *testing.T) {
	for _, tc := range []struct {
		name string
		opts *DeleteOptions
	}{
		{"yes false", &DeleteOptions{Yes: false}},
		{"nil options", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := DeleteResult(&Config{}, tc.opts)
			if result == nil || result.Success || result.Code != output.CodePbConfirmationRequired {
				t.Fatalf("DeleteResult(%s) = %+v, want CodePbConfirmationRequired", tc.name, result)
			}
			if !strings.Contains(result.Message+result.Detail, "--yes") {
				t.Fatalf("delete confirmation error should mention --yes, got %q / %q", result.Message, result.Detail)
			}
		})
	}
}

func TestIsStanzaExistsMessage(t *testing.T) {
	tests := []struct {
		message string
		want    bool
	}{
		{"stanza 'pg-meta' already exists", true},
		{"stanza data already exists", true},
		{"Stanza Exists", true},
		{"stanza does not exist", false},
		{"stanza created successfully", false},
		{"something else entirely", false},
		{"", false},
	}
	for _, tt := range tests {
		if got := isStanzaExistsMessage(tt.message); got != tt.want {
			t.Errorf("isStanzaExistsMessage(%q) = %v, want %v", tt.message, got, tt.want)
		}
	}
}

func TestPbConfigErrorResult(t *testing.T) {
	tests := []struct {
		name         string
		err          error
		fallbackCode int
		wantCode     int
	}{
		{
			name:         "config file not found sentinel",
			err:          fmt.Errorf("%w: config file not found: /etc/pgbackrest/pgbackrest.conf", ErrConfigNotFound),
			fallbackCode: output.CodePbStanzaCreateFailed,
			wantCode:     output.CodePbConfigNotFound,
		},
		{
			name:         "wrapped config sentinel through resolution chain",
			err:          fmt.Errorf("cannot detect stanza: %w (use --stanza to specify)", fmt.Errorf("%w: cannot read config file: permission denied", ErrConfigNotFound)),
			fallbackCode: output.CodePbStanzaCreateFailed,
			wantCode:     output.CodePbConfigNotFound,
		},
		{
			name:         "stanza not found sentinel",
			err:          fmt.Errorf("%w: no stanza defined in /etc/pgbackrest/pgbackrest.conf", ErrStanzaNotFound),
			fallbackCode: output.CodePbStanzaCreateFailed,
			wantCode:     output.CodePbStanzaNotFound,
		},
		{
			name:         "wrapped stanza sentinel through resolution chain",
			err:          fmt.Errorf("cannot detect stanza: %w (use --stanza to specify)", fmt.Errorf("%w: no stanza defined in x.conf", ErrStanzaNotFound)),
			fallbackCode: output.CodePbStanzaCreateFailed,
			wantCode:     output.CodePbStanzaNotFound,
		},
		{
			name:         "fallback for unknown error",
			err:          errors.New("some unknown error occurred"),
			fallbackCode: output.CodePbStanzaCreateFailed,
			wantCode:     output.CodePbStanzaCreateFailed,
		},
		{
			name:         "message substrings alone no longer classify",
			err:          errors.New("config file not found: /etc/pgbackrest/pgbackrest.conf"),
			fallbackCode: output.CodePbStanzaCreateFailed,
			wantCode:     output.CodePbStanzaCreateFailed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := pbConfigErrorResult(tt.err, tt.fallbackCode, "test message")
			if result == nil || result.Code != tt.wantCode {
				t.Errorf("pbConfigErrorResult() = %+v, want code %d", result, tt.wantCode)
			}
		})
	}
}
