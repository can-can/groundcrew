package broker

import (
	"bytes"
	"encoding/json"
	"fmt"
)

// Default limits for the Claude prompt-cache thrashing circuit breaker.
const (
	DefaultMaxCacheWrite     = 2_500_000
	DefaultMaxCold5mRewrites = 4
	DefaultCold5mThreshold   = 100_000
	defaultMaxGuardLineBytes = 4 << 20
	maxRetainedLineCap       = 64 << 10
)

// CacheGuardConfig configures CacheGuard limits. Zero values get the defaults.
type CacheGuardConfig struct {
	MaxCacheWrite     int
	MaxCold5mRewrites int
	Cold5mThreshold   int
	MaxLineBytes      int
}

type cacheMsgState struct {
	cacheWrite    int
	countedCold5m bool
}

// CacheGuard passively scans newline-delimited JSON stdout from a Claude run
// and trips when cumulative cache_creation_input_tokens or repeated large 5m
// cache rewrites indicate prompt-cache thrashing. It never alters stdout bytes
// and handles arbitrarily large or non-JSON lines without failing the stream.
type CacheGuard struct {
	cfg             CacheGuardConfig
	buf             []byte
	overflow        bool
	seen            map[string]cacheMsgState
	totalCacheWrite int
	cold5mCount     int
	tripped         bool
	reason          string
}

func NewCacheGuard(cfg CacheGuardConfig) *CacheGuard {
	if cfg.MaxCacheWrite <= 0 {
		cfg.MaxCacheWrite = DefaultMaxCacheWrite
	}
	if cfg.MaxCold5mRewrites <= 0 {
		cfg.MaxCold5mRewrites = DefaultMaxCold5mRewrites
	}
	if cfg.Cold5mThreshold <= 0 {
		cfg.Cold5mThreshold = DefaultCold5mThreshold
	}
	if cfg.MaxLineBytes <= 0 {
		cfg.MaxLineBytes = defaultMaxGuardLineBytes
	}
	return &CacheGuard{
		cfg:  cfg,
		seen: map[string]cacheMsgState{},
	}
}

// Feed inspects a raw stdout chunk (which may contain partial or multiple lines).
// It never modifies chunk. When the breaker trips for the first time, Feed
// returns the non-empty stop reason; otherwise it returns "".
func (g *CacheGuard) Feed(chunk []byte) string {
	if g.tripped || len(chunk) == 0 {
		return ""
	}
	for len(chunk) > 0 {
		nl := bytes.IndexByte(chunk, '\n')
		if nl < 0 {
			if !g.overflow {
				if len(g.buf)+len(chunk) > g.cfg.MaxLineBytes {
					g.overflow = true
					g.buf = nil
				} else {
					g.buf = append(g.buf, chunk...)
				}
			}
			return ""
		}
		part := chunk[:nl]
		chunk = chunk[nl+1:]
		if g.overflow {
			g.overflow = false
			g.buf = nil
			continue
		}
		if len(g.buf) == 0 {
			if len(part) <= g.cfg.MaxLineBytes {
				g.scanLine(part)
			}
		} else {
			if len(g.buf)+len(part) <= g.cfg.MaxLineBytes {
				g.buf = append(g.buf, part...)
				g.scanLine(g.buf)
			}
			if cap(g.buf) > maxRetainedLineCap {
				g.buf = nil
			} else {
				g.buf = g.buf[:0]
			}
		}
		if g.tripped {
			return g.reason
		}
	}
	return ""
}

// TotalCacheWrite returns the deduplicated sum of cache_creation_input_tokens seen so far.
func (g *CacheGuard) TotalCacheWrite() int { return g.totalCacheWrite }

// Cold5mCount returns the number of unique assistant messages whose
// ephemeral_5m_input_tokens reached Cold5mThreshold.
func (g *CacheGuard) Cold5mCount() int { return g.cold5mCount }

// Reason returns the trip reason, or "" if not tripped.
func (g *CacheGuard) Reason() string { return g.reason }

var (
	assistantMarker     = []byte(`"assistant"`)
	cacheCreationMarker = []byte(`"cache_creation`)
)

func (g *CacheGuard) scanLine(line []byte) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' || !bytes.Contains(line, assistantMarker) || !bytes.Contains(line, cacheCreationMarker) {
		return
	}
	var ev struct {
		Type    string `json:"type"`
		Message struct {
			ID    string `json:"id"`
			Usage struct {
				CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
				CacheCreation            struct {
					Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens"`
				} `json:"cache_creation"`
			} `json:"usage"`
		} `json:"message"`
	}
	if json.Unmarshal(line, &ev) != nil || ev.Type != "assistant" {
		return
	}
	cw := ev.Message.Usage.CacheCreationInputTokens
	e5m := ev.Message.Usage.CacheCreation.Ephemeral5mInputTokens
	if cw < 0 {
		cw = 0
	}
	if e5m < 0 {
		e5m = 0
	}
	if cw == 0 && e5m == 0 {
		return
	}
	isCold5m := e5m >= g.cfg.Cold5mThreshold
	if id := ev.Message.ID; id != "" {
		st := g.seen[id]
		if cw > st.cacheWrite {
			g.totalCacheWrite += cw - st.cacheWrite
			st.cacheWrite = cw
		}
		if isCold5m && !st.countedCold5m {
			g.cold5mCount++
			st.countedCold5m = true
		}
		g.seen[id] = st
	} else {
		g.totalCacheWrite += cw
		if isCold5m {
			g.cold5mCount++
		}
	}
	switch {
	case g.totalCacheWrite >= g.cfg.MaxCacheWrite:
		g.tripped = true
		g.reason = fmt.Sprintf("stopped by broker: prompt-cache thrashing detected (cache_write=%d reached limit %d, cold_5m_rewrites=%d)",
			g.totalCacheWrite, g.cfg.MaxCacheWrite, g.cold5mCount)
	case g.cold5mCount >= g.cfg.MaxCold5mRewrites:
		g.tripped = true
		g.reason = fmt.Sprintf("stopped by broker: prompt-cache thrashing detected (cold_5m_rewrites=%d reached limit %d, cache_write=%d)",
			g.cold5mCount, g.cfg.MaxCold5mRewrites, g.totalCacheWrite)
	}
}
