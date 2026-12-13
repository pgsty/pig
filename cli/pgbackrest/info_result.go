/*
Copyright 2018-2026 Ruohang Feng <rh@vonng.com>

pb info structured output result and DTO.
*/
package pgbackrest

import (
	"errors"
	"fmt"
	"strings"

	"pig/internal/output"
)

func InfoResult(cfg *Config, opts *InfoOptions) *output.Result {
	set := ""
	if opts != nil {
		set = opts.Set
	}
	data, failure := readInfo(cfg, set)
	if failure != nil {
		return failure
	}
	return output.OK("pgBackRest backup info retrieved", data)
}

// readInfo applies one status policy to info and list backup. A multi-stanza
// response can contain a mix of healthy and unhealthy stanzas.
func readInfo(cfg *Config, set string) (*output.EmbeddedJSON, *output.Result) {
	effCfg, err := GetEffectiveConfig(cfg)
	if err != nil {
		return nil, pbConfigErrorResult(err, output.CodePbInfoFailed, "Failed to get pgBackRest configuration")
	}
	raw, records, err := fetchInfoJSON(effCfg, set)
	if err != nil {
		return nil, infoReadFailure(err)
	}
	data := output.NewEmbeddedJSON([]byte(raw))
	if len(records) == 0 {
		return &data, output.Fail(output.CodePbStanzaNotFound, "No stanza information found").WithDetail("pgbackrest info returned empty result")
	}
	if len(records) != 1 || records[0].Status.Code == 0 {
		return &data, nil
	}
	status := records[0].Status
	code := output.CodePbInfoFailed
	if status.MissingStanza() {
		code = output.CodePbStanzaNotFound
	}
	if status.Message == "" {
		status.Message = fmt.Sprintf("pgBackRest reported stanza status %d", status.Code)
	}
	return &data, output.Fail(code, status.Message).WithData(data)
}

// containsAny checks if s contains any of the substrings. This is reserved
// for classifying native pgbackrest output; pig's own configuration errors
// are classified via sentinel errors (pbConfigErrorResult).
func containsAny(s string, substrings ...string) bool {
	for _, substr := range substrings {
		if strings.Contains(s, substr) {
			return true
		}
	}
	return false
}

// isStanzaNotFoundMessage checks if a status message indicates stanza is missing.
func isStanzaNotFoundMessage(message string) bool {
	lower := strings.ToLower(message)
	return strings.Contains(lower, "stanza") && containsAny(lower, "not found", "missing", "does not exist")
}

func infoReadFailure(err error) *output.Result {
	if errors.Is(err, errInvalidInfoJSON) {
		return output.Fail(output.CodePbInfoFailed, "Failed to parse pgbackrest info output").WithDetail(err.Error())
	}
	return output.Fail(output.CodePbInfoFailed, "Failed to execute pgbackrest info").WithDetail(err.Error())
}
