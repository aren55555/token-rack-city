// SPDX-License-Identifier: AGPL-3.0-or-later
// Copyright (C) 2026 Aren Patel

package web

import (
	"cmp"
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	trcv1 "github.com/aren55555/token-rack-city/protocol/gen/go/trc/v1"
	"github.com/aren55555/token-rack-city/server/internal/pricing"
	"github.com/aren55555/token-rack-city/server/internal/store"
)

// tab is a link in a row of choices.
type tab struct {
	Label, URL string
	Active     bool
}

func metricTabs(path string, cur metric, keep ...string) []tab {
	var out []tab
	for _, m := range metrics {
		out = append(out, tab{m.Label, query(path, append(slices.Clone(keep), "metric", m.Key)...), m.Key == cur.Key})
	}
	return out
}

func periodTabs(path string, cur period, keep ...string) []tab {
	var out []tab
	for _, p := range periods {
		out = append(out, tab{p.Label, query(path, append(slices.Clone(keep), "period", p.Key)...), p.Key == cur.Key})
	}
	return out
}

// loc is the viewer's time zone, which the page's script stores in a
// cookie; UTC until then.
func (h *Handler) loc(r *http.Request) *time.Location {
	if c, err := r.Cookie("tz"); err == nil && c.Value != "" && len(c.Value) < 64 {
		if l, err := time.LoadLocation(c.Value); err == nil {
			return l
		}
	}
	return time.UTC
}

// bucketTexts returns a hover title per bucket and a few axis labels.
func bucketTexts(w window, loc *time.Location) (titles, labels []string) {
	every := max(1, w.buckets/6)
	for i := range w.buckets {
		start := w.from.Add(time.Duration(i) * w.step).In(loc)
		end := start.Add(w.step)
		var title, label string
		switch {
		case w.step < time.Hour*24 && w.d <= 24*time.Hour:
			title, label = start.Format("Mon 15:04"), start.Format("15:04")
		case w.step < 24*time.Hour:
			title, label = start.Format("Mon 2 Jan 15:04")+"–"+end.Format("15:04"), start.Format("Mon 2")
		case w.step == 24*time.Hour:
			title, label = start.Format("Mon 2 Jan"), start.Format("2 Jan")
		default:
			title, label = start.Format("2 Jan")+"–"+end.Add(-time.Second).Format("2 Jan"), start.Format("2 Jan")
		}
		titles = append(titles, title)
		if i%every == 0 {
			labels = append(labels, label)
		} else {
			labels = append(labels, "")
		}
	}
	return titles, labels
}

func age(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

type boardRow struct {
	Rank                 int
	ID, Name             string
	Value                string
	Bar                  float64
	Spark                sparkline
	TopModel, LastReport string
	You, Owner, Left     bool
	Badges               []badge
}

func (h *Handler) leaderboard(w http.ResponseWriter, r *http.Request, me *store.Member) {
	m := metricByKey(r.FormValue("metric"))
	p := periodByKey(r.FormValue("period"), "7d")
	now := h.Now()
	win := newWindow(p, now)
	v := newValuer(m, h.Prices)
	stand := newStandings(h, h.loc(r))
	type acc struct {
		total   float64
		buckets []float64
		models  tally
	}
	accs := map[string]*acc{}
	var group float64
	err := h.Store.Scan(win.from, win.to, func(pt store.Point) {
		stand.add(pt)
		val := v.value(pt)
		if val == 0 {
			return
		}
		a := accs[pt.Member]
		if a == nil {
			a = &acc{buckets: make([]float64, p.buckets), models: tally{}}
			accs[pt.Member] = a
		}
		a.total += val
		group += val
		if b := win.bucket(pt.Time); b >= 0 {
			a.buckets[b] += val
		}
		a.models[pricing.Family(pt.Model)] += val
	})
	if err != nil {
		h.serverError(w, err)
		return
	}
	members, err := h.Store.AllMembers()
	if err != nil {
		h.serverError(w, err)
		return
	}
	joined := map[string]time.Time{}
	for _, mem := range members {
		if !mem.Inactive {
			joined[mem.ID] = mem.CreateTime
		}
	}
	badges := stand.badges(joined, now)
	var rows []boardRow
	var top float64
	totals := map[string]float64{}
	for _, mem := range members {
		a := accs[mem.ID]
		if mem.Inactive && a == nil {
			continue
		}
		row := boardRow{ID: mem.ID, Name: mem.DisplayName, You: mem.ID == me.ID, Owner: mem.Owner, Left: mem.Inactive, LastReport: "never", Badges: badges[mem.ID]}
		if !mem.LastReportTime.IsZero() {
			row.LastReport = age(now.Sub(mem.LastReportTime))
		}
		if a != nil {
			totals[mem.ID] = a.total
			top = max(top, a.total)
			row.Value = fmtValue(m, a.total)
			row.Spark = newSparkline(a.buckets)
			if ms := a.models.ranked(); len(ms) > 0 {
				row.TopModel = ms[0].Name
			}
		} else {
			row.Value = fmtValue(m, 0)
			row.Spark = newSparkline(make([]float64, p.buckets))
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(a, b boardRow) int {
		if c := cmp.Compare(totals[b.ID], totals[a.ID]); c != 0 {
			return c
		}
		return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	for i := range rows {
		if t := totals[rows[i].ID]; t > 0 {
			rows[i].Rank = i + 1
			rows[i].Bar = t / top
		}
	}
	h.render(w, r, http.StatusOK, "board.html", me, map[string]any{
		"Title":    "Leaderboard",
		"Metric":   m,
		"Period":   p,
		"Metrics":  metricTabs("/", m, "period", p.Key),
		"Periods":  periodTabs("/", p, "metric", m.Key),
		"Rows":     rows,
		"Group":    fmtValue(m, group),
		"Unpriced": v.Unpriced(),
	})
}

// card is a headline number.
type card struct {
	Label, Value, URL string
	Active            bool
}

// typeCounts collects counts by token type, and their cost.
type typeCounts struct {
	counts map[trcv1.TokenType]int64
	cost   float64
}

func (t *typeCounts) add(pt store.Point, cost *valuer) {
	if t.counts == nil {
		t.counts = map[trcv1.TokenType]int64{}
	}
	t.counts[pt.Type] += pt.Count
	t.cost += cost.value(pt)
}

func (t typeCounts) value(m metric) float64 {
	if m.cost {
		return t.cost
	}
	var v int64
	for _, typ := range m.types {
		v += t.counts[typ]
	}
	return float64(v)
}

// cards returns a card per metric, each linking to that metric's view.
func (t typeCounts) cards(path string, cur metric, keep ...string) []card {
	var out []card
	for _, m := range metrics {
		out = append(out, card{Label: m.Label, Value: m.Amount(t.value(m)), URL: query(path, append(slices.Clone(keep), "metric", m.Key)...), Active: m.Key == cur.Key})
	}
	return out
}

type toolRow struct {
	Tool   string
	Values []string
}

func toolTable(tools map[string]*typeCounts) []toolRow {
	var names []string
	for t := range tools {
		names = append(names, t)
	}
	slices.Sort(names)
	var out []toolRow
	for _, n := range names {
		row := toolRow{Tool: n}
		for _, m := range metrics {
			row.Values = append(row.Values, fmtValue(m, tools[n].value(m)))
		}
		out = append(out, row)
	}
	return out
}

func (h *Handler) member(w http.ResponseWriter, r *http.Request, me *store.Member) {
	mem, err := h.Store.Member(r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		h.notFound(w, r)
		return
	}
	if err != nil {
		h.serverError(w, err)
		return
	}
	m := metricByKey(r.FormValue("metric"))
	p := periodByKey(r.FormValue("period"), "30d")
	now := h.Now()
	loc := h.loc(r)
	win := newWindow(p, now)
	from := win.to.AddDate(0, 0, -372) // the heatmap's year
	if win.from.Before(from) {
		from = win.from
	}
	v := newValuer(m, h.Prices)
	cost := newValuer(metricByKey("cost"), h.Prices)
	var all typeCounts
	tools := map[string]*typeCounts{}
	models := tally{}
	trend := make([]float64, p.buckets)
	days := map[string]float64{}
	err = h.Store.Scan(from, win.to, func(pt store.Point) {
		if pt.Member != mem.ID {
			return
		}
		val := v.value(pt)
		day := pt.Time.In(loc)
		if pt.Daily {
			day = pt.Time // downsampled days are UTC days
		}
		days[day.Format(time.DateOnly)] += val
		b := win.bucket(pt.Time)
		if b < 0 {
			return
		}
		trend[b] += val
		models[pricing.Family(pt.Model)] += val
		all.add(pt, cost)
		t := tools[pt.Tool]
		if t == nil {
			t = &typeCounts{}
			tools[pt.Tool] = t
		}
		t.add(pt, cost)
	})
	if err != nil {
		h.serverError(w, err)
		return
	}
	devices, err := h.Store.Devices(mem.ID)
	if err != nil {
		h.serverError(w, err)
		return
	}
	path := "/members/" + mem.ID
	titles, labels := bucketTexts(win, loc)
	for i := range titles {
		titles[i] += ": " + fmtValue(m, trend[i]) + " " + m.Unit()
	}
	last := "never"
	if !mem.LastReportTime.IsZero() {
		last = age(now.Sub(mem.LastReportTime))
	}
	h.render(w, r, http.StatusOK, "member.html", me, map[string]any{
		"Title":      mem.DisplayName,
		"Member":     mem,
		"You":        mem.ID == me.ID,
		"Metric":     m,
		"Period":     p,
		"Periods":    periodTabs(path, p, "metric", m.Key),
		"Cards":      all.cards(path, m, "period", p.Key),
		"Models":     withBars(models.ranked(), 8),
		"Trend":      newColumnChart(m, trend, titles, labels, narrowChart),
		"Heatmap":    newHeatmap(m, days, now.In(loc)),
		"Tools":      toolTable(tools),
		"Headers":    metrics,
		"Devices":    len(devices),
		"LastReport": last,
		"Joined":     mem.CreateTime.In(loc).Format("2 Jan 2006"),
		"TZ":         loc.String(),
		"Unpriced":   cost.Unpriced(),
		"Compare":    query("/compare", "m", me.ID, "m", mem.ID, "metric", m.Key, "period", p.Key),
	})
}

// MaxCompare is how many members the compare view overlays.
const MaxCompare = 8

type pick struct {
	ID, Name string
	Checked  bool
}

func (h *Handler) compare(w http.ResponseWriter, r *http.Request, me *store.Member) {
	m := metricByKey(r.FormValue("metric"))
	p := periodByKey(r.FormValue("period"), "30d")
	members, err := h.Store.AllMembers()
	if err != nil {
		h.serverError(w, err)
		return
	}
	byID := map[string]store.Member{}
	for _, mem := range members {
		byID[mem.ID] = mem
	}
	var ids []string
	for _, id := range r.Form["m"] {
		if _, ok := byID[id]; ok && !slices.Contains(ids, id) && len(ids) < MaxCompare {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		ids = []string{me.ID}
	}
	now := h.Now()
	loc := h.loc(r)
	win := newWindow(p, now)
	v := newValuer(m, h.Prices)
	cost := newValuer(metricByKey("cost"), h.Prices)
	values := make([][]float64, len(ids))
	counts := make([]typeCounts, len(ids))
	for i := range values {
		values[i] = make([]float64, p.buckets)
	}
	err = h.Store.Scan(win.from, win.to, func(pt store.Point) {
		i := slices.Index(ids, pt.Member)
		if i < 0 {
			return
		}
		if b := win.bucket(pt.Time); b >= 0 {
			values[i][b] += v.value(pt)
		}
		counts[i].add(pt, cost)
	})
	if err != nil {
		h.serverError(w, err)
		return
	}
	var names []string
	for _, id := range ids {
		names = append(names, byID[id].DisplayName)
	}
	titles, labels := bucketTexts(win, loc)
	chart := newLineChart(m, names, values, titles, labels, wideChart)

	type compareRow struct {
		Metric metric
		Values []string
		Best   int // index of the largest value, or -1
	}
	var table []compareRow
	for _, mt := range metrics {
		row := compareRow{Metric: mt, Best: -1}
		var best float64
		for i := range ids {
			val := counts[i].value(mt)
			row.Values = append(row.Values, fmtValue(mt, val))
			if val > best {
				best, row.Best = val, i
			}
		}
		table = append(table, row)
	}
	var picks []pick
	for _, mem := range members {
		if !mem.Inactive || slices.Contains(ids, mem.ID) {
			picks = append(picks, pick{mem.ID, mem.DisplayName, slices.Contains(ids, mem.ID)})
		}
	}
	slices.SortFunc(picks, func(a, b pick) int { return cmp.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	keep := []string{}
	for _, id := range ids {
		keep = append(keep, "m", id)
	}
	h.render(w, r, http.StatusOK, "compare.html", me, map[string]any{
		"Title":    "Compare",
		"Metric":   m,
		"Period":   p,
		"Metrics":  metricTabs("/compare", m, append(keep, "period", p.Key)...),
		"Periods":  periodTabs("/compare", p, append(keep, "metric", m.Key)...),
		"Chart":    chart,
		"Names":    names,
		"Table":    table,
		"Picks":    picks,
		"Max":      MaxCompare,
		"TZ":       loc.String(),
		"Unpriced": cost.Unpriced(),
	})
}

func (h *Handler) overview(w http.ResponseWriter, r *http.Request, me *store.Member) {
	m := metricByKey(r.FormValue("metric"))
	p := periodByKey(r.FormValue("period"), "7d")
	now := h.Now()
	loc := h.loc(r)
	win := newWindow(p, now)
	v := newValuer(m, h.Prices)
	cost := newValuer(metricByKey("cost"), h.Prices)
	var all typeCounts
	models, tools := tally{}, tally{}
	hours := make([]float64, 24)
	active := map[string]bool{}
	err := h.Store.Scan(win.from, win.to, func(pt store.Point) {
		val := v.value(pt)
		all.add(pt, cost)
		active[pt.Member] = true
		models[pricing.Family(pt.Model)] += val
		tools[pt.Tool] += val
		if !pt.Daily {
			hours[pt.Time.In(loc).Hour()] += val
		}
	})
	if err != nil {
		h.serverError(w, err)
		return
	}
	members, err := h.Store.Members()
	if err != nil {
		h.serverError(w, err)
		return
	}
	var titles, labels []string
	for hr := range 24 {
		titles = append(titles, fmt.Sprintf("%02d:00–%02d:59: %s %s", hr, hr, fmtValue(m, hours[hr]), m.Unit()))
		if hr%6 == 0 {
			labels = append(labels, fmt.Sprintf("%02d:00", hr))
		} else {
			labels = append(labels, "")
		}
	}
	var fetched string
	if h.Prices != nil && !h.Prices.Fetched().IsZero() {
		fetched = age(now.Sub(h.Prices.Fetched()))
	}
	h.render(w, r, http.StatusOK, "overview.html", me, map[string]any{
		"Title":         "Overview",
		"Metric":        m,
		"Period":        p,
		"Periods":       periodTabs("/overview", p, "metric", m.Key),
		"Cards":         all.cards("/overview", m, "period", p.Key),
		"Models":        withBars(models.ranked(), 8),
		"Tools":         withBars(tools.ranked(), 8),
		"Hours":         newColumnChart(m, hours, titles, labels, wideChart),
		"Active":        len(active),
		"Members":       len(members),
		"TZ":            loc.String(),
		"Unpriced":      cost.Unpriced(),
		"PricesFetched": fetched,
	})
}

type passkeyRow struct {
	ID, Name, Created, LastUsed string
}

func (h *Handler) account(w http.ResponseWriter, r *http.Request, me *store.Member) {
	ps, err := h.Store.Passkeys(me.ID)
	if err != nil {
		h.serverError(w, err)
		return
	}
	loc := h.loc(r)
	var rows []passkeyRow
	for _, p := range ps {
		row := passkeyRow{ID: base64.RawURLEncoding.EncodeToString(p.ID), Name: p.Name, Created: p.CreateTime.In(loc).Format("2 Jan 2006"), LastUsed: "never"}
		if !p.LastUseTime.IsZero() {
			row.LastUsed = age(h.Now().Sub(p.LastUseTime))
		}
		rows = append(rows, row)
	}
	h.render(w, r, http.StatusOK, "account.html", me, map[string]any{
		"Title":    "You",
		"Passkeys": rows,
		"CanAdd":   h.wa != nil,
	})
}

// Invites, for the owner.

const (
	maxInviteUses = 1000
	maxInviteDays = 90
)

func (h *Handler) invites(w http.ResponseWriter, r *http.Request, me *store.Member) {
	if !me.Owner {
		h.render(w, r, http.StatusForbidden, "message.html", me, map[string]any{"Heading": "Owner only", "Text": "Only the board's owner can invite people."})
		return
	}
	body := map[string]any{"Title": "Invites", "MaxUses": maxInviteUses, "MaxDays": maxInviteDays}
	if r.Method == http.MethodPost {
		uses, err1 := strconv.Atoi(r.FormValue("uses"))
		days, err2 := strconv.Atoi(r.FormValue("days"))
		switch {
		case err1 != nil || uses < 1 || uses > maxInviteUses:
			body["Error"] = fmt.Sprintf("Uses must be 1 to %d.", maxInviteUses)
		case err2 != nil || days < 1 || days > maxInviteDays:
			body["Error"] = fmt.Sprintf("Invites must expire within 1 to %d days.", maxInviteDays)
		default:
			now := h.Now()
			inv, code, err := h.Store.CreateInvite(uses, now.Add(time.Duration(days)*24*time.Hour), false, now)
			if err != nil {
				h.serverError(w, err)
				return
			}
			h.Log.Info("invite created", "invite", inv.ID, "max_uses", uses, "expires", inv.ExpireTime)
			body["NewURL"] = h.Store.Config().WebURL + "/join/" + code
		}
	}
	invs, err := h.Store.Invites(h.Now())
	if err != nil {
		h.serverError(w, err)
		return
	}
	type inviteRow struct {
		ID, Uses, Expires string
	}
	loc := h.loc(r)
	var rows []inviteRow
	for _, inv := range invs {
		if inv.Owner {
			continue
		}
		rows = append(rows, inviteRow{inv.ID, fmt.Sprintf("%d of %d", inv.UseCount, inv.MaxUses), inv.ExpireTime.In(loc).Format("Mon 2 Jan 15:04")})
	}
	body["Invites"] = rows
	h.render(w, r, http.StatusOK, "invites.html", me, body)
}

func (h *Handler) revokeInvite(w http.ResponseWriter, r *http.Request, me *store.Member) {
	if !me.Owner {
		h.notFound(w, r)
		return
	}
	if err := h.Store.DeleteInvite(r.PathValue("id")); err != nil && !errors.Is(err, store.ErrNotFound) {
		h.serverError(w, err)
		return
	}
	h.Log.Info("invite revoked", "invite", r.PathValue("id"))
	http.Redirect(w, r, "/invites", http.StatusSeeOther)
}

func (h *Handler) home(w http.ResponseWriter, r *http.Request) {
	if me := h.viewer(r); me != nil {
		h.leaderboard(w, r, me)
		return
	}
	h.render(w, r, http.StatusOK, "home.html", nil, map[string]any{"Title": ""})
}

func (h *Handler) join(w http.ResponseWriter, r *http.Request) {
	code := store.NormalizeCode(r.PathValue("code"))
	inv, err := h.Store.InviteByCode(code)
	body := map[string]any{"Title": "Join", "JoinURL": h.Store.Config().WebURL + "/join/" + r.PathValue("code")}
	valid := err == nil && inv.Usable(h.Now())
	body["Valid"] = valid
	if valid {
		body["Expires"] = inv.ExpireTime
		if o, err := h.Store.Owner(); err == nil && !inv.Owner {
			body["Owner"] = o.DisplayName
		}
	}
	body["Installs"] = installs(r.UserAgent())
	status := http.StatusOK
	if !valid {
		status = http.StatusNotFound
	}
	h.render(w, r, status, "join.html", h.viewer(r), body)
}

// releases is where trc's packages are published.
const releases = "https://github.com/aren55555/token-rack-city/releases/latest/download/"

// install is how to install trc on one OS.
type install struct {
	OS       string
	Open     bool // the visitor's OS, as far as the browser says
	Commands []string
	Note     string
}

// installs lists install commands per OS, the visitor's first.
func installs(ua string) []install {
	all := []install{
		{OS: "macOS", Commands: []string{"brew install --cask aren55555/tap/trc"}},
		{OS: "Windows", Commands: []string{"winget install aren55555.trc"},
			Note: "Or with Scoop: scoop bucket add aren55555 https://github.com/aren55555/scoop-bucket, then scoop install trc. There's also an installer: " + releases + "trc_amd64.msi. Open a new terminal before joining."},
		{OS: "Linux (Debian, Ubuntu)", Commands: []string{"curl -fLO " + releases + "trc_$(dpkg --print-architecture).deb", "sudo apt install ./trc_$(dpkg --print-architecture).deb"}},
		{OS: "Linux (Fedora, RHEL)", Commands: []string{"sudo dnf install " + releases + "trc_$(uname -m).rpm"}},
	}
	open := -1
	switch {
	case strings.Contains(ua, "Windows"):
		open = 1
	case strings.Contains(ua, "Mac OS X") && !strings.Contains(ua, "iPhone") && !strings.Contains(ua, "iPad"):
		open = 0
	case strings.Contains(ua, "Fedora"), strings.Contains(ua, "Red Hat"):
		open = 3
	case strings.Contains(ua, "Linux") && !strings.Contains(ua, "Android"):
		open = 2
	}
	if open < 0 {
		return all
	}
	all[open].Open = true
	return append([]install{all[open]}, append(all[:open:open], all[open+1:]...)...)
}
