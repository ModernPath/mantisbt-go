package triage

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	providerOutcomeLimit   = 4096
	providerNoMatch        = "no_match"
	providerDuplicate      = "duplicate"
	providerSimilarFailure = "similar_failure"
)

var providerToken = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

func parseProviderOutcome(body []byte) (kind, token, reason string, err error) {
	if len(body) == 0 || len(body) > providerOutcomeLimit || !utf8.Valid(body) {
		return "", "", "", ErrProvider
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	start, err := dec.Token()
	if err != nil || start != json.Delim('{') {
		return "", "", "", ErrProvider
	}
	fields := make(map[string]string, 3)
	for dec.More() {
		field, err := dec.Token()
		name, ok := field.(string)
		if err != nil || !ok || (name != "kind" && name != "token" && name != "reason") {
			return "", "", "", ErrProvider
		}
		if _, present := fields[name]; present {
			return "", "", "", ErrProvider
		}
		value, err := dec.Token()
		text, ok := value.(string)
		if err != nil || !ok {
			return "", "", "", ErrProvider
		}
		fields[name] = text
	}
	end, err := dec.Token()
	if err != nil || end != json.Delim('}') {
		return "", "", "", ErrProvider
	}
	if _, err := dec.Token(); err != io.EOF {
		return "", "", "", ErrProvider
	}
	switch fields["kind"] {
	case providerNoMatch:
		if len(fields) == 1 {
			return providerNoMatch, "", "", nil
		}
	case providerDuplicate:
		if len(fields) == 3 && providerToken.MatchString(fields["token"]) && fields["reason"] == providerSimilarFailure {
			return providerDuplicate, fields["token"], providerSimilarFailure, nil
		}
	}
	return "", "", "", ErrProvider
}

// DeterministicProvider is a local rehearsal provider for the bounded request.
// A weak or tied comparison produces no suggestion.
type DeterministicProvider struct{}

func (DeterministicProvider) Review(ctx context.Context, request ProviderRequest) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if len(request.Candidates) > MaxCandidates {
		return nil, ErrProvider
	}
	sourceSummary := triageTerms(request.Source.Summary)
	sourceAll := triageTerms(request.Source.Summary + " " + request.Source.Description)
	bestToken, bestScore, tied := "", 0, false
	for _, candidate := range request.Candidates {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !providerToken.MatchString(candidate.Token) {
			continue
		}
		candidateSummary := triageTerms(candidate.Summary)
		candidateAll := triageTerms(candidate.Summary + " " + candidate.Description)
		shared := sharedTriageTerms(sourceAll, candidateAll)
		if shared < 3 || shared*2 < min(len(sourceAll), len(candidateAll)) || sharedTriageTerms(sourceSummary, candidateSummary) < 2 {
			continue
		}
		if shared > bestScore {
			bestToken, bestScore, tied = candidate.Token, shared, false
		} else if shared == bestScore {
			tied = true
		}
	}
	if bestToken == "" || tied {
		return []byte(`{"kind":"no_match"}`), nil
	}
	return json.Marshal(struct {
		Kind   string `json:"kind"`
		Token  string `json:"token"`
		Reason string `json:"reason"`
	}{Kind: providerDuplicate, Token: bestToken, Reason: providerSimilarFailure})
}

func triageTerms(value string) map[string]bool {
	terms := make(map[string]bool)
	for _, term := range strings.FieldsFunc(strings.ToLower(value), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	}) {
		if utf8.RuneCountInString(term) < 3 {
			continue
		}
		switch term {
		case "about", "after", "and", "before", "from", "have", "into", "issue", "that", "the", "there", "this", "when", "where", "with":
			continue
		}
		terms[term] = true
	}
	return terms
}

func sharedTriageTerms(first, second map[string]bool) int {
	shared := 0
	for term := range first {
		if second[term] {
			shared++
		}
	}
	return shared
}
