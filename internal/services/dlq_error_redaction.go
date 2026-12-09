package services

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"time"

	"go.uber.org/zap"
)

// DEV-1031: before DEV-1030, SalesforceAPIError.Error() carried the whole response body of the
// citizen API, which echoes personal data (nome, e-mail, telefone, endereço, data de nascimento).
// The sync worker stored that text in the "error" field of every DLQ item. DEV-1030 stops new
// writes; this file rewrites the items already in the DLQs. Only the "error" field changes: its
// Salesforce response body becomes the same safe summary the new Error() produces (status,
// code and message of the "errors" envelope, size of the body and names of its top-level keys).
// The rest of the item (original_job, failed_at, field order) stays byte for byte, so the retry
// and DLQ policy and the runbook's reprocessing steps are unchanged.

const (
	// dlqErrorSweepPageSize is how many DLQ items one LRANGE reads.
	dlqErrorSweepPageSize = 200
	// dlqErrorSweepMaxPasses bounds the passes over one DLQ: an item moved or replaced between
	// the read and the compare-and-set is retried in the next pass.
	dlqErrorSweepMaxPasses = 3
	// dlqErrorSweepTimeout bounds the whole sweep of one worker start.
	dlqErrorSweepTimeout = 5 * time.Minute
	// legacyReliableDLQPrefix is the DLQ key the reliable queues (salesforce_sync, salesforce_push,
	// mobilidade_invite_email) used before their keys got a hash tag (syncDLQKey).
	legacyReliableDLQPrefix = "sync:dlq:"

	// salesforceBodyMaxKeys and salesforceBodyMaxKeyLen mirror the limits of the safe summary
	// SalesforceAPIError.Error() produces, so old and new DLQ items read the same.
	salesforceBodyMaxKeys   = 20
	salesforceBodyMaxKeyLen = 48

	// salesforceCreateDecodePrefix starts the error of a 2xx create response that could not be
	// decoded. Old versions appended the first 200 bytes of the body; the size-only text below
	// replaces it (the old code truncated the body, so its real size is not known).
	salesforceCreateDecodePrefix    = "failed to decode salesforce create response: "
	salesforceDecodeSizeUnavailable = "unexpected body (size unavailable)"
)

var (
	// salesforceStatusMarkerRe finds "salesforce API status <code>", the start of
	// SalesforceAPIError.Error(); what follows it is the part to check.
	salesforceStatusMarkerRe = regexp.MustCompile(`salesforce API status [0-9]{3}`)

	// salesforceSummaryRe is the safe form of the text after the status: the summary of a response
	// body without envelope (DEV-1030), optionally followed by the correlation id.
	salesforceSummaryRe = regexp.MustCompile(`^ \(response body: [0-9]+ bytes(?:, keys: [A-Za-z0-9_.,-]+)?\)(?: \[correlation_id=[A-Za-z0-9._:-]{1,128}\])?$`)

	// salesforceEnvelopeRe is the other safe form: ": <code> (<message>)" of the "errors" envelope
	// (code and message are the part of the response the error is allowed to keep), optionally
	// followed by the correlation id. A raw body never starts with an identifier-like code
	// followed by " (".
	salesforceEnvelopeRe = regexp.MustCompile(`^: [A-Za-z0-9_.:-]{1,64} \((?s:.*)\)(?: \[correlation_id=[A-Za-z0-9._:-]{1,128}\])?$`)

	// salesforceDecodeSafeRe lists what may follow "failed to decode salesforce create response: ":
	// the encoding/json errors and the size-only form of DEV-1030. Anything else is a body prefix.
	salesforceDecodeSafeRe = regexp.MustCompile(`^(?:unexpected body of [0-9]+ bytes|unexpected body \(size unavailable\)|unexpected end of JSON input|EOF|json: .*|invalid character .*)$`)

	// salesforceBodyKeyRe keeps only identifier-like key names: a key that does not look like a
	// field name could itself be a personal value.
	salesforceBodyKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_.-]*$`)
)

// redactSalesforceResponseBody returns text with the Salesforce response body that old versions
// embedded in the error replaced by its safe summary, and whether it changed anything. Text that
// already is in the safe form (the DEV-1030 output) and text without a Salesforce body come back
// unchanged, so the function is idempotent.
func redactSalesforceResponseBody(text string) (string, bool) {
	changed := false
	if redacted, ok := redactSalesforceStatusBody(text); ok {
		text, changed = redacted, true
	}
	if redacted, ok := redactSalesforceCreateDecodeBody(text); ok {
		text, changed = redacted, true
	}
	return text, changed
}

// redactSalesforceStatusBody handles "[prefix: ]salesforce API status <code>: <raw body>". The
// SalesforceAPIError is always the last wrapped error, so everything after the status belongs to it.
func redactSalesforceStatusBody(text string) (string, bool) {
	loc := salesforceStatusMarkerRe.FindStringIndex(text)
	if loc == nil {
		return text, false
	}
	head, rest := text[:loc[1]], text[loc[1]:]
	if rest == "" || salesforceSummaryRe.MatchString(rest) || salesforceEnvelopeRe.MatchString(rest) {
		return text, false
	}
	body := strings.TrimPrefix(rest, ": ")
	return head + salesforceBodySummary(body), true
}

// redactSalesforceCreateDecodeBody handles "failed to decode salesforce create response: <body
// prefix>", which old versions built from the first 200 bytes of the response.
func redactSalesforceCreateDecodeBody(text string) (string, bool) {
	idx := strings.Index(text, salesforceCreateDecodePrefix)
	if idx < 0 {
		return text, false
	}
	end := idx + len(salesforceCreateDecodePrefix)
	if salesforceDecodeSafeRe.MatchString(text[end:]) {
		return text, false
	}
	return text[:end] + salesforceDecodeSizeUnavailable, true
}

// salesforceBodySummary describes a response body without any of its values: " (response body:
// <n> bytes[, keys: <names>])", the form SalesforceAPIError.Error() uses.
func salesforceBodySummary(body string) string {
	var b strings.Builder
	fmt.Fprintf(&b, " (response body: %d bytes", len(body))
	if keys := salesforceBodyKeys(body); len(keys) > 0 {
		fmt.Fprintf(&b, ", keys: %s", strings.Join(keys, ","))
	}
	b.WriteString(")")
	return b.String()
}

// salesforceBodyKeys returns the sorted, identifier-like names of the top-level keys of a JSON
// object body, at most salesforceBodyMaxKeys of them.
func salesforceBodyKeys(body string) []string {
	body = strings.TrimSpace(body)
	if !strings.HasPrefix(body, "{") {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &fields); err != nil {
		return nil
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		if len(key) <= salesforceBodyMaxKeyLen && salesforceBodyKeyRe.MatchString(key) {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	if len(keys) > salesforceBodyMaxKeys {
		keys = keys[:salesforceBodyMaxKeys]
	}
	return keys
}

// redactDLQItemError rewrites the top-level "error" field of a serialized DLQJob and returns the
// new item and whether it changed. The bytes outside the value of "error" are kept as they are
// (no re-marshal), so original_job.data, numbers and the field order do not move. An item that
// is not a JSON object, has no string "error", or has nothing to redact comes back unchanged.
func redactDLQItemError(item string) (string, bool) {
	dec := json.NewDecoder(strings.NewReader(item))
	if tok, err := dec.Token(); err != nil || tok != json.Delim('{') {
		return item, false
	}
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return item, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return item, false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return item, false
		}
		if key != "error" {
			continue
		}
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return item, false
		}
		redacted, changed := redactSalesforceResponseBody(text)
		if !changed {
			return item, false
		}
		encoded, err := json.Marshal(redacted)
		if err != nil {
			return item, false
		}
		end := int(dec.InputOffset())
		start := end - len(raw)
		if start < 0 || end > len(item) || item[start:end] != string(raw) {
			return item, false
		}
		return item[:start] + string(encoded) + item[end:], true
	}
	return item, false
}

// luaReplaceListItem sets the list item at ARGV[1] to ARGV[3] only while it still is ARGV[2].
// Returns 1 when replaced, 0 when the item moved or changed (the caller retries on the next pass).
const luaReplaceListItem = `
if redis.call('LINDEX', KEYS[1], ARGV[1]) ~= ARGV[2] then
  return 0
end
redis.call('LSET', KEYS[1], ARGV[1], ARGV[3])
return 1
`

// dlqErrorSweepStats counts what one sweep did to a DLQ.
type dlqErrorSweepStats struct {
	Inspected int
	Rewritten int
	// Conflicts are items still waiting to be rewritten after the last pass because they moved
	// or changed between the read and the compare-and-set.
	Conflicts int
}

func (s *dlqErrorSweepStats) add(other dlqErrorSweepStats) {
	s.Inspected += other.Inspected
	s.Rewritten += other.Rewritten
	s.Conflicts += other.Conflicts
}

// dlqErrorSweepTarget is a DLQ list the sweep reads.
type dlqErrorSweepTarget struct {
	Queue string
	Key   string
}

// dlqErrorSweepTargets lists the DLQ keys to sweep: the DLQ of every queue the worker consumes
// and, for the reliable queues, the key without hash tag that older versions wrote to.
func dlqErrorSweepTargets() []dlqErrorSweepTarget {
	var targets []dlqErrorSweepTarget
	for _, queue := range monitoredDLQQueues() {
		key := syncDLQKey(queue)
		targets = append(targets, dlqErrorSweepTarget{Queue: queue, Key: key})
		if legacy := legacyReliableDLQPrefix + queue; legacy != key {
			targets = append(targets, dlqErrorSweepTarget{Queue: queue, Key: legacy})
		}
	}
	return targets
}

// startDLQErrorRedaction runs redactDLQErrors in the background, bounded by dlqErrorSweepTimeout
// and by Stop. It runs at every start: the step is idempotent, and a DLQ item written by a pod
// of the previous version during a rolling deploy is rewritten by the next start.
func (s *SyncService) startDLQErrorRedaction() {
	ctx, cancel := context.WithTimeout(context.Background(), dlqErrorSweepTimeout)
	s.cancelDLQRedaction = cancel
	go func() {
		defer cancel()
		s.redactDLQErrors(ctx)
	}()
}

// redactDLQErrors rewrites the "error" field of the DLQ items that still hold a Salesforce
// response body (DEV-1031), in every DLQ of the sync queues. It is idempotent and safe to run
// from several pods at once (each replacement is a compare-and-set), so every worker start runs
// it. A failure on one DLQ is logged and does not stop the others.
func (s *SyncService) redactDLQErrors(ctx context.Context) dlqErrorSweepStats {
	start := time.Now()
	var total dlqErrorSweepStats
	for _, target := range dlqErrorSweepTargets() {
		if ctx.Err() != nil {
			break
		}
		stats, err := s.redactDLQKeyErrors(ctx, target.Key)
		total.add(stats)
		if err != nil {
			s.logger.Warn("dlq error redaction failed",
				zap.String("queue", target.Queue),
				zap.Int("rewritten", stats.Rewritten),
				zap.Error(err))
			continue
		}
		if stats.Rewritten > 0 || stats.Conflicts > 0 {
			logFn := s.logger.Info
			if stats.Conflicts > 0 {
				logFn = s.logger.Warn
			}
			logFn("dlq error redaction rewrote items",
				zap.String("queue", target.Queue),
				zap.Int("inspected", stats.Inspected),
				zap.Int("rewritten", stats.Rewritten),
				zap.Int("pending_conflicts", stats.Conflicts))
		}
	}
	s.logger.Info("dlq error redaction finished",
		zap.Int("inspected", total.Inspected),
		zap.Int("rewritten", total.Rewritten),
		zap.Int("pending_conflicts", total.Conflicts),
		zap.Duration("duration", time.Since(start)))
	return total
}

// redactDLQKeyErrors sweeps one DLQ list. The pass reads from the tail with negative indexes:
// a job pushed to the head by a worker meanwhile does not move the items still to read.
func (s *SyncService) redactDLQKeyErrors(ctx context.Context, key string) (dlqErrorSweepStats, error) {
	var total dlqErrorSweepStats
	for pass := 1; pass <= dlqErrorSweepMaxPasses; pass++ {
		stats, err := s.redactDLQKeyPass(ctx, key)
		if pass == 1 {
			total.Inspected = stats.Inspected
		}
		total.Rewritten += stats.Rewritten
		total.Conflicts = stats.Conflicts
		if err != nil {
			return total, err
		}
		if stats.Conflicts == 0 {
			break
		}
	}
	return total, nil
}

func (s *SyncService) redactDLQKeyPass(ctx context.Context, key string) (dlqErrorSweepStats, error) {
	var stats dlqErrorSweepStats
	for offset := int64(0); ; offset += dlqErrorSweepPageSize {
		first, last := -(offset + dlqErrorSweepPageSize), -(offset + 1)
		items, err := s.redis.LRange(ctx, key, first, last).Result()
		if err != nil {
			return stats, fmt.Errorf("failed to read DLQ page: %w", err)
		}
		for i, item := range items {
			stats.Inspected++
			redacted, changed := redactDLQItemError(item)
			if !changed {
				continue
			}
			// Index of the item counted from the tail: the page ends at "last".
			index := last - int64(len(items)-1-i)
			replaced, err := s.redis.Eval(ctx, luaReplaceListItem, []string{key}, index, item, redacted).Int64()
			if err != nil {
				return stats, fmt.Errorf("failed to rewrite DLQ item: %w", err)
			}
			if replaced == 1 {
				stats.Rewritten++
			} else {
				stats.Conflicts++
			}
		}
		if int64(len(items)) < dlqErrorSweepPageSize {
			return stats, nil
		}
		if err := ctx.Err(); err != nil {
			return stats, fmt.Errorf("DLQ error redaction interrupted: %w", err)
		}
	}
}
