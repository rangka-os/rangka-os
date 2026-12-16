package meta

import (
	"regexp"
	"strconv"
	"strings"
	"time"
)

// Virtual is a virtual model's source (contract 0157 §1): Source is "connector" or "query".
type Virtual struct {
	Source string
	Key    string // the field whose value names a record; "" = the row's name
	// connector source
	Connector string
	List      VirtualCall
	Get       *VirtualCall // nil: a record is found in the list
	Page      *VirtualPage
	Fields    map[string]string // field -> dot path in a row
	Cache     time.Duration
	// query source
	Models []string
	Query  string
}

// VirtualCall is one action of a connector source: Rows is the output field that holds the rows (list) or the row
// (get); Input maps action inputs to input words (VirtualInputWord).
type VirtualCall struct {
	Action string
	Rows   string
	Input  map[string]any
}

// VirtualPage reads a connector source's list in pages (contract 0157 §3).
type VirtualPage struct {
	Input, SizeInput string
	Offset           bool // style: offset
	Size, Max        int
}

// Limits of contract 0157.
const (
	VirtualMaxRows      = 10000
	VirtualDefaultCache = 30 * time.Second
	VirtualMaxCache     = 300 * time.Second
)

// VirtualConflicts are the model keys a virtual model cannot have (contract 0157 §6 virtual_conflict), in report order.
var VirtualConflicts = []string{"is_child", "is_submittable", "append_only", "single", "tree", "workflow", "naming", "naming_on",
	"allow_rename", "valuation", "stock", "approvals", "assign", "actions", "automations", "on_submit", "on_cancel", "rules",
	"track_changes", "trash", "realtime"}

// VirtualRefusedTypes are the field types a virtual model cannot have: no plain value comes from a source.
var VirtualRefusedTypes = map[string]bool{"table": true, "multilink": true, "dynamic_link": true, "attach": true, "image": true,
	"signature": true, "password": true, "money": true}

// VirtualKeyTypes are the field types that may name a virtual record.
var VirtualKeyTypes = map[string]bool{"data": true, "int": true, "barcode": true, "email": true, "phone": true, "select": true, "link": true}

// virtualIdentRe is a field name in filter.<field>.
var virtualIdentRe = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// VirtualQueryParams are the only parameters a query source's statement may use; the kernel binds them.
var VirtualQueryParams = map[string]bool{"today": true, "user": true}

func parseVirtual(raw map[string]any) *Virtual {
	vm := asMap(raw["virtual"])
	if vm == nil {
		return nil
	}
	v := &Virtual{Source: str(vm, "source"), Key: str(vm, "key"), Connector: str(vm, "connector"), Query: str(vm, "query"),
		Models: strList(vm["models"]), Cache: VirtualDefaultCache}
	if v.Source != "connector" && v.Source != "query" {
		return nil
	}
	if l := asMap(vm["list"]); l != nil {
		v.List = VirtualCall{Action: str(l, "action"), Rows: str(l, "rows"), Input: asMap(l["input"])}
		if p := asMap(l["page"]); p != nil {
			v.Page = &VirtualPage{Input: str(p, "input"), SizeInput: str(p, "size_input"), Offset: str(p, "style") == "offset",
				Size: integer(p, "size"), Max: integer(p, "max")}
			if v.Page.Size <= 0 {
				v.Page.Size = 50
			}
			v.Page.Size = min(v.Page.Size, 500)
			if v.Page.Max <= 0 {
				v.Page.Max = 1
			}
			v.Page.Max = min(v.Page.Max, 20)
		}
	}
	if g := asMap(vm["get"]); g != nil {
		v.Get = &VirtualCall{Action: str(g, "action"), Rows: str(g, "row"), Input: asMap(g["input"])}
	}
	if f := asMap(vm["fields"]); f != nil {
		v.Fields = map[string]string{}
		for k, x := range f {
			if s, ok := x.(string); ok && s != "" {
				v.Fields[k] = s
			}
		}
	}
	if c, ok := vm["cache"].(string); ok && strings.HasSuffix(c, "s") {
		if n, err := strconv.Atoi(strings.TrimSuffix(c, "s")); err == nil && n >= 0 {
			v.Cache = min(time.Duration(n)*time.Second, VirtualMaxCache)
		}
	}
	return v
}

// IsVirtual reports whether m is a virtual model (contract 0157). Safe on nil.
func (m *Model) IsVirtual() bool { return m != nil && m.Virtual != nil }

// VirtualInputWord classifies an input value of a connector source (contract 0157 §1): kind is "q", "name",
// "filter" (arg: the field), "fixed" (arg unused; the value itself) or "" when the value is none of them.
func VirtualInputWord(v any) (kind, arg string) {
	switch x := v.(type) {
	case bool, int, int64, float64:
		return "fixed", ""
	case string:
		switch {
		case x == "q", x == "name":
			return x, ""
		case strings.HasPrefix(x, "filter.") && virtualIdentRe.MatchString(strings.TrimPrefix(x, "filter.")):
			return "filter", strings.TrimPrefix(x, "filter.")
		case len(x) >= 2 && x[0] == '\'' && x[len(x)-1] == '\'' && !strings.Contains(x[1:len(x)-1], "'"):
			return "fixed", ""
		}
	}
	return "", ""
}

// VirtualFixed is the value a fixed input word stands for: a quoted text without its quotes, else the value.
func VirtualFixed(v any) any {
	if s, ok := v.(string); ok && len(s) >= 2 && s[0] == '\'' {
		return s[1 : len(s)-1]
	}
	return v
}
