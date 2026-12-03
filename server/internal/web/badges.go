// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package web

import (
	"time"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

// badge marks a member on the leaderboard who leads at something over the
// period shown.
type badge struct {
	Name, Title, Class string
}

// standing is what badges are judged on, for one member over the period.
type standing struct {
	tokens, cost, cacheRead, inputSide, night float64
}

// standings collects every member's standing from a Scan.
type standings struct {
	by          map[string]*standing
	tokens, usd *valuer
	loc         *time.Location
}

func newStandings(h *Handler, loc *time.Location) *standings {
	return &standings{by: map[string]*standing{}, tokens: newValuer(metricByKey("tokens"), h.Prices), usd: newValuer(metricByKey("cost"), h.Prices), loc: loc}
}

func (s *standings) add(pt store.Point) {
	st := s.by[pt.Member]
	if st == nil {
		st = &standing{}
		s.by[pt.Member] = st
	}
	t := s.tokens.value(pt)
	st.tokens += t
	st.cost += s.usd.value(pt)
	switch pt.Type {
	case trcv1.TokenType_CACHE_READ:
		st.cacheRead += float64(pt.Count)
		st.inputSide += float64(pt.Count)
	case trcv1.TokenType_INPUT, trcv1.TokenType_CACHE_WRITE:
		st.inputSide += float64(pt.Count)
	}
	// Downsampled days have no hours, so only hourly detail counts.
	if !pt.Daily && pt.Time.In(s.loc).Hour() < 5 {
		st.night += t
	}
}

// newInTown is how recently a member joined for the New in Town badge.
const newInTown = 7 * 24 * time.Hour

// badges awards each badge to the one member who leads at it, if anyone
// has any of it. joined has each current member's join time.
func (s *standings) badges(joined map[string]time.Time, now time.Time) map[string][]badge {
	out := map[string][]badge{}
	award := func(b badge, score func(*standing) float64) {
		var best string
		var top float64
		for id, st := range s.by {
			v := score(st)
			if v > top || (v == top && v > 0 && id < best) {
				best, top = id, v
			}
		}
		if best != "" {
			out[best] = append(out[best], b)
		}
	}
	award(badge{"Mayor", "Most tokens in this period", "gold"}, func(st *standing) float64 { return st.tokens })
	award(badge{"Big Spender", "Highest estimated API cost in this period", "green"}, func(st *standing) float64 { return st.cost })
	award(badge{"Cache Money", "Biggest share of input read from the cache in this period (at least 1 rack of input)", "green"}, func(st *standing) float64 {
		if st.inputSide < rack {
			return 0
		}
		return st.cacheRead / st.inputSide
	})
	award(badge{"Night Shift", "Most tokens between midnight and 5 am, your time, in this period", "pink"}, func(st *standing) float64 { return st.night })
	for id, t := range joined {
		if now.Sub(t) < newInTown {
			out[id] = append(out[id], badge{"New in Town", "Joined in the last week", "muted"})
		}
	}
	return out
}
