package meta

import (
	"fmt"
	htemplate "html/template"
	ttemplate "text/template"
	"text/template/parse"
)

// RangeOverNumber refuses a print template that ranges over a number (contract 0135 §3): `{{range 100000000}}` loops
// before printing anything and cannot be stopped. A number literal, a parenthesised one, and a variable that is ever
// given a number literal count. t is an *html/template.Template or a *text/template.Template; nil for anything else.
func RangeOverNumber(t any) error {
	var trees []*parse.Tree
	switch x := t.(type) {
	case *htemplate.Template:
		for _, tt := range x.Templates() {
			if tt.Tree != nil {
				trees = append(trees, tt.Tree)
			}
		}
	case *ttemplate.Template:
		for _, tt := range x.Templates() {
			if tt.Tree != nil {
				trees = append(trees, tt.Tree)
			}
		}
	}
	nums := map[string]bool{}
	for _, tr := range trees { // first the variables given a number (any scope: a name is enough to refuse)
		walkNodes(tr.Root, func(n parse.Node) {
			if p, ok := n.(*parse.PipeNode); ok && len(p.Decl) > 0 && numberPipe(p, nums) {
				for _, v := range p.Decl {
					nums[v.Ident[0]] = true
				}
			}
		})
	}
	for _, tr := range trees {
		var bad parse.Node
		walkNodes(tr.Root, func(n parse.Node) {
			if r, ok := n.(*parse.RangeNode); ok && bad == nil && numberPipe(r.Pipe, nums) {
				bad = r
			}
		})
		if bad != nil {
			loc, _ := tr.ErrorContext(bad)
			return fmt.Errorf("template: %s: range over a number is not allowed in a print template", loc)
		}
	}
	return nil
}

// numberPipe reports whether a pipeline is a lone number: a literal, a parenthesised number, or a variable in nums.
func numberPipe(p *parse.PipeNode, nums map[string]bool) bool {
	if p == nil || len(p.Cmds) != 1 || len(p.Cmds[0].Args) != 1 {
		return false
	}
	switch a := p.Cmds[0].Args[0].(type) {
	case *parse.NumberNode:
		return true
	case *parse.PipeNode:
		return numberPipe(a, nums)
	case *parse.VariableNode:
		return len(a.Ident) == 1 && nums[a.Ident[0]]
	}
	return false
}

// walkNodes calls fn on n and every node below it, pipelines and their arguments included.
func walkNodes(n parse.Node, fn func(parse.Node)) {
	if n == nil {
		return
	}
	switch x := n.(type) { // a node a parent holds as a typed nil (an action without a pipeline)
	case *parse.PipeNode:
		if x == nil {
			return
		}
	case *parse.ListNode:
		if x == nil {
			return
		}
	}
	fn(n)
	switch x := n.(type) {
	case *parse.ListNode:
		for _, c := range x.Nodes {
			walkNodes(c, fn)
		}
	case *parse.ActionNode:
		walkNodes(x.Pipe, fn)
	case *parse.PipeNode:
		for _, c := range x.Cmds {
			walkNodes(c, fn)
		}
	case *parse.CommandNode:
		for _, a := range x.Args {
			walkNodes(a, fn)
		}
	case *parse.IfNode:
		walkBranch(&x.BranchNode, fn)
	case *parse.RangeNode:
		walkBranch(&x.BranchNode, fn)
	case *parse.WithNode:
		walkBranch(&x.BranchNode, fn)
	case *parse.TemplateNode:
		walkNodes(x.Pipe, fn)
	}
}

func walkBranch(b *parse.BranchNode, fn func(parse.Node)) {
	walkNodes(b.Pipe, fn)
	walkNodes(b.List, fn)
	walkNodes(b.ElseList, fn)
}
