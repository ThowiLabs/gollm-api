package llmapi

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Quotas (block 2), semantics ported from the original's
// services/ratelimit.ts + key-budget.ts (pinned c40b958), not its
// code: per (platform, model_id, key_id) sliding windows over
// rate_limit_usage rows kind='request'|'tokens'; rpm/tpm slide
// 60s, rpd/tpd slide 24h except google, whose daily window starts
// at Pacific midnight. NULL limit = unlimited. A request is
// blocked when count >= limit; tokens when used+estimate > limit.
// Monthly key caps (api_keys.monthly_*_cap, 0 = unlimited) read
// key_monthly_usage (maintained by the original's trigger on
// requests) for the current UTC month; blocked at >= request cap
// or when used+estimate would pass the token cap.
//
// Filter order in Chat: candidate order (fallback priority, or
// profile priority for auto:<profile>; favorites first only for
// plain auto) -> vision filter -> cooldown (KeysFor) ->
// TokenHarbor allowance -> quotas. A quota-blocked key/model is
// skipped in auto; when nothing could be tried the client gets
// 429 quota_exceeded with Retry-After.

// QuotaVerdict is one candidate key's quota answer.
type QuotaVerdict struct {
	Allowed       bool
	Reason        string // rpm_limit|rpd_limit|tpm_limit|tpd_limit|monthly_request_cap|monthly_token_cap
	Message       string
	RetryAfterSec int64
}

// QuotaStore is the optional Store extension for quotas/profiles.
// The production DBStore implements it; simple fakes may not.
type QuotaStore interface {
	CheckQuota(ctx context.Context, model Model, key Key, estimatedTokens int64, now time.Time) (QuotaVerdict, error)
	RecordUsage(ctx context.Context, model Model, key Key, tokens int64, now time.Time)
}

// ProfileStore is the optional Store extension for auto:<profile>.
type ProfileStore interface {
	// ProfileModels returns the enabled chain of the named profile
	// in priority order; found=false when no such profile exists.
	ProfileModels(ctx context.Context, name string) (models []Model, found bool, err error)
	ProfileNames(ctx context.Context) ([]string, error)
}

// EstimateTokens is the admission estimate: ~4 chars per token of
// message text plus max_tokens/max_completion_tokens when the
// client capped output. It guards tpm/tpd/monthly admission; the
// recorded usage is the provider's real usage block.
func EstimateTokens(raw []byte) int64 {
	var req struct {
		Messages []struct {
			Content   json.RawMessage `json:"content"`
			ToolCalls json.RawMessage `json:"tool_calls"`
		} `json:"messages"`
		Tools               json.RawMessage `json:"tools"`
		MaxTokens           int64           `json:"max_tokens"`
		MaxCompletionTokens int64           `json:"max_completion_tokens"`
	}
	if json.Unmarshal(raw, &req) != nil {
		return int64(len(raw) / 4)
	}
	var chars int64
	// Tool definitions and replayed tool calls are prompt too;
	// ignoring them under-admits agent traffic against tpm/tpd.
	chars += int64(len(req.Tools))
	for _, m := range req.Messages {
		chars += int64(len(m.ToolCalls))
		var text string
		if json.Unmarshal(m.Content, &text) == nil {
			chars += int64(len(text))
			continue
		}
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(m.Content, &parts) == nil {
			for _, p := range parts {
				chars += int64(len(p.Text))
				if p.Type == "image_url" || p.Type == "input_image" || p.Type == "image" {
					chars += 4000 // ~1000 tokens per image
				}
			}
		}
	}
	est := chars / 4
	maxOut := req.MaxTokens
	if req.MaxCompletionTokens > maxOut {
		maxOut = req.MaxCompletionTokens
	}
	if maxOut > 0 {
		est += maxOut
	}
	if est < 1 {
		est = 1
	}
	return est
}

// DailyWindowStart is when the rpd/tpd window began: Pacific
// midnight for google, now-24h (sliding) for everyone else.
func DailyWindowStart(platform string, now time.Time) time.Time {
	if platform != "google" {
		return now.Add(-24 * time.Hour)
	}
	return pacificMidnight(now)
}

// pacificMidnight computes America/Los_Angeles midnight without
// tzdata (static binary): PST=UTC-8, PDT=UTC-7 from the second
// Sunday of March 10:00 UTC to the first Sunday of November
// 09:00 UTC (US rules since 2007).
func pacificMidnight(now time.Time) time.Time {
	utc := now.UTC()
	// Pacific date: try both offsets, the one whose local date's
	// midnight is <= now and latest wins.
	var best time.Time
	for _, offset := range []time.Duration{-8 * time.Hour, -7 * time.Hour} {
		local := utc.Add(offset)
		midnightLocalAsUTC := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC)
		candidate := midnightLocalAsUTC.Add(-offset)
		if !candidate.After(utc) && candidate.After(best) {
			best = candidate
		}
	}
	// DST transition days: verify the offset in effect at the
	// candidate; if it differs, recompute with the right one.
	if off := pacificOffset(best); best.Add(off).Hour() != 0 {
		local := utc.Add(off)
		best = time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC).Add(-off)
	}
	return best
}

func pacificOffset(t time.Time) time.Duration {
	utc := t.UTC()
	year := utc.Year()
	dstStart := nthSunday(year, time.March, 2).Add(10 * time.Hour) // 02:00 PST
	dstEnd := nthSunday(year, time.November, 1).Add(9 * time.Hour) // 02:00 PDT
	if !utc.Before(dstStart) && utc.Before(dstEnd) {
		return -7 * time.Hour
	}
	return -8 * time.Hour
}

func nthSunday(year int, month time.Month, n int) time.Time {
	d := time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
	// Days until first Sunday (Weekday: Sunday=0).
	add := (7 - int(d.Weekday())) % 7
	return d.AddDate(0, 0, add+7*(n-1))
}

// SecondsUntilNextMonth is the monthly-cap Retry-After.
func SecondsUntilNextMonth(now time.Time) int64 {
	utc := now.UTC()
	next := time.Date(utc.Year(), utc.Month()+1, 1, 0, 0, 0, 0, time.UTC)
	sec := int64(next.Sub(utc).Seconds())
	if sec < 1 {
		sec = 1
	}
	return sec
}

func quotaMessage(model Model, reason string, retryAfter int64) string {
	return fmt.Sprintf("cuota alcanzada para %s (%s) en %s; reintenta en ~%ds",
		model.ModelID, reason, model.Platform, retryAfter)
}
