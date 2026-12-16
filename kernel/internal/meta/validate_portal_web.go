package meta

import (
	"fmt"
	"sort"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/rk"
)

// Web pages (contract 0158 "Validation"): the checks of a page file. check_web_page in rangka_validate.py is the
// same checks in the same order.

// webPage checks a page's own slots and its blocks; pages names the site's pages by name (a site page replaces a
// unit's), so a block can name a catalogue, a form or a blog.
func (v *validator) webPage(p *Portal) {
	raw, path := p.Raw, p.Doc.Path
	for i, b := range asList(raw["blocks"]) {
		blk := asMap(b)
		t, _ := blk["type"].(string)
		keys, ok := WebBlockKeys[t]
		if blk == nil || !ok {
			continue // a schema error
		}
		v.webBlock(p, fmt.Sprintf("blocks/%d", i), t, keys, blk)
	}
	seen := map[string]bool{}
	for i, c := range asList(asMap(raw["blog"])["categories"]) {
		val := str(asMap(c), "value")
		if val == "" {
			continue
		}
		if seen[val] {
			v.rep.extra("error", path, fmt.Sprintf("blog/categories/%d", i), "web_category", fmt.Sprintf(`category "%s" is given twice`, val))
		}
		seen[val] = true
	}
}

func (v *validator) webBlock(p *Portal, where, t string, keys []string, blk map[string]any) {
	path := p.Doc.Path
	for _, k := range WebBlockAllKeys {
		if _, has := blk[k]; has && !contains(keys, k) {
			v.rep.extra("error", path, where+"/"+k, "web_block_unused", fmt.Sprintf(`"%s" is not a key of a %s block`, k, t))
		}
	}
	for _, k := range WebBlockNeed[t] {
		if _, has := blk[k]; !has {
			v.rep.extra("error", path, where, "web_block_missing", fmt.Sprintf(`a %s block needs "%s"`, t, k))
		}
	}
	switch t {
	case "hero":
		if btn := asMap(blk["button"]); btn != nil {
			_, hasHref := btn["href"]
			_, hasPage := btn["page"]
			switch {
			case !hasHref && !hasPage:
				v.rep.extra("error", path, where+"/button", "web_block_missing", `a button needs "href" or "page"`)
			case hasHref && hasPage:
				v.rep.extra("error", path, where+"/button", "web_block_unused", `a button takes "href" or "page", not both`)
			}
			if h, ok := btn["href"].(string); ok && !WebHrefOK(h) {
				v.rep.extra("error", path, where+"/button/href", "web_link", fmt.Sprintf(`"%s" is not an http(s), mailto or tel link`, h))
			}
			if pn, ok := btn["page"].(string); ok {
				if q := v.reg.Portals[pn]; q == nil || q.Type != "page" {
					v.rep.extra("error", path, where+"/button/page", "web_page_ref", fmt.Sprintf(`"%s" is not a web page`, pn))
				}
			}
		}
	case "menu":
		cn, ok := blk["catalogue"].(string)
		if !ok {
			return
		}
		q := v.reg.Portals[cn]
		if q == nil || q.Type != "catalogue" {
			v.rep.extra("error", path, where+"/catalogue", "web_page_ref", fmt.Sprintf(`"%s" is not a catalogue page`, cn))
			return
		}
		_, hasAt := blk["at"]
		switch {
		case q.Anchored() && !hasAt:
			v.rep.extra("error", path, where, "web_block_missing", fmt.Sprintf(`catalogue %s has one address per %s: a menu block needs "at"`, cn, q.AnchorModel))
		case !q.Anchored() && hasAt:
			v.rep.extra("error", path, where+"/at", "web_block_unused", fmt.Sprintf(`catalogue %s has one address; "at" names an address of an anchored catalogue`, cn))
		}
	case "contact":
		any := false
		for _, k := range keys {
			if _, has := blk[k]; has && k != "title" {
				any = true
			}
		}
		if !any {
			v.rep.extra("error", path, where, "web_block_missing", "a contact block needs at least one of form, whatsapp, phone, email, address, hours")
		}
		if fn, ok := blk["form"].(string); ok {
			if q := v.reg.Portals[fn]; q == nil || q.Type != "intake" {
				v.rep.extra("error", path, where+"/form", "web_page_ref", fmt.Sprintf(`"%s" is not an intake page`, fn))
			}
		}
		for _, k := range []string{"whatsapp", "phone"} {
			if s, ok := blk[k].(string); ok && WebPhoneDigits(s) == "" {
				v.rep.extra("error", path, where+"/"+k, "web_link", fmt.Sprintf(`"%s" is not a phone number`, s))
			}
		}
		if s, ok := blk["email"].(string); ok && !WebEmailOK(s) {
			v.rep.extra("error", path, where+"/email", "web_link", fmt.Sprintf(`"%s" is not an e-mail address`, s))
		}
		v.webHours(path, where+"/hours", asMap(blk["hours"]))
	case "posts":
		bn, ok := blk["blog"].(string)
		if !ok {
			return
		}
		q := v.reg.Portals[bn]
		if q == nil || q.Type != "page" || asMap(q.Raw["blog"]) == nil {
			v.rep.extra("error", path, where+"/blog", "web_page_ref", fmt.Sprintf(`"%s" is not a blog page`, bn))
			return
		}
		if c, ok := blk["category"].(string); ok && q.Web.Category(c) == nil {
			v.rep.extra("error", path, where+"/category", "web_category", fmt.Sprintf(`"%s" is not a category of blog %s`, c, bn))
		}
	}
}

// WebEmailOK: one "@" with a name before it and a dot inside the domain, no spaces.
func WebEmailOK(s string) bool {
	at := strings.Index(s, "@")
	if at < 1 || strings.Count(s, "@") != 1 || strings.ContainsAny(s, " \t\r\n<>\"'") {
		return false
	}
	dom := s[at+1:]
	dot := strings.Index(dom, ".")
	return dot > 0 && dot < len(dom)-1
}

// webHours checks a contact block's opening hours (web_hours): each window parses with its end after its start, and
// the windows of one day do not overlap.
func (v *validator) webHours(path, where string, hours map[string]any) {
	for _, day := range PortalWeekdays {
		var wins []PortalWindow
		for i, x := range asList(hours[day]) {
			s, _ := x.(string)
			w, ok := ParsePortalWindow(s)
			if !ok {
				v.rep.extra("error", path, fmt.Sprintf("%s/%s/%d", where, day, i), "web_hours", fmt.Sprintf(`"%s" is not a window HH:MM-HH:MM that ends after it starts`, s))
				continue
			}
			wins = append(wins, w)
		}
		sort.Slice(wins, func(i, j int) bool { return wins[i].Start < wins[j].Start })
		for i := 1; i < len(wins); i++ {
			if wins[i].Start < wins[i-1].End {
				v.rep.extra("error", path, where+"/"+day, "web_hours", fmt.Sprintf("the windows of %s overlap", day))
				break
			}
		}
	}
}

// webHomes reports every page after the first (by name) that says home: true (web_home_twice). Only the pages that
// take effect count: a site page replaces a unit page of its name.
func (v *validator) webHomes() {
	var homes []string
	for _, n := range sortedKeysM(v.reg.Portals) {
		if q := v.reg.Portals[n]; q.Type == "page" && q.Raw["home"] == true && !v.skip(q.App) {
			homes = append(homes, n)
		}
	}
	for _, n := range homes[min(1, len(homes)):] {
		q := v.reg.Portals[n]
		v.rep.extra("error", q.Doc.Path, "home", "web_home_twice", fmt.Sprintf(`page "%s" is already the home page`, homes[0]))
	}
}

// WebDraft is a page file given as JSON (the app's editor before it saves) parsed as a site page named name.
func WebDraft(name string, raw map[string]any) *Portal {
	return parsePortal("", name, "", &rk.Doc{Path: "portal/" + name + ".rk", Data: raw})
}

// CheckWebDraft runs a page draft through the page checks of the validators (slots and blocks against the installed
// pages); it returns the first error as "<where>: <message>", or "" when there is none. The schema's bounds are
// checked when the change set validates; the renderer reads only what it understands.
func CheckWebDraft(reg *Registry, raw map[string]any) string {
	p := WebDraft("draft", raw)
	if len(p.Web.Blocks) > WebBlocksMax {
		return fmt.Sprintf("blocks: at most %d blocks", WebBlocksMax)
	}
	v := &validator{reg: reg, rep: &Report{}}
	if v.portalSlots(p) {
		v.webPage(p)
	}
	for _, it := range append(v.rep.Items, v.rep.Extra...) {
		if it.Level == "error" {
			return it.Where + ": " + it.Message
		}
	}
	return ""
}
