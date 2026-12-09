package richtext

import "testing"

func TestSanitize(t *testing.T) {
	cases := []struct{ in, want string }{
		{`<p>Halo <strong>dunia</strong></p>`, `<p>Halo <strong>dunia</strong></p>`},
		{`<p onclick="alert(1)" style="color:red" class="x">a</p>`, `<p>a</p>`},
		{`<script>alert(1)</script><p>ok</p>`, `<p>ok</p>`},
		{`<SCRIPT type="text/javascript">alert(1)</SCRIPT>b`, `b`},
		{`<style>p{}</style><b>x</b>`, `<b>x</b>`},
		{`<img src=x onerror=alert(1)>teks`, `teks`},
		{`<a href="javascript:alert(1)">x</a>`, `<a>x</a>`},
		{`<a href="JaVaScRiPt:alert(1)" onmouseover="x">x</a>`, `<a>x</a>`},
		{`<a href="https://rangka.id/x?a=1&b=2" target="_blank">x</a>`, `<a href="https://rangka.id/x?a=1&amp;b=2">x</a>`},
		{`<a href="mailto:a@b.id">m</a>`, `<a href="mailto:a@b.id">m</a>`},
		{`<a href="/relative">r</a>`, `<a>r</a>`},
		{`<div><span>a</span> <font color=red>b</font></div>`, `a b`},
		{`<ul><li>satu<li>dua</ul>`, `<ul><li>satu<li>dua</li></li></ul>`},
		{`<p>tidak ditutup`, `<p>tidak ditutup</p>`},
		{`</p>teks</b>`, `teks`},
		{`<!-- c --><p>x</p>`, `<p>x</p>`},
		{`<iframe src="https://evil"></iframe><svg><script>a</script></svg>z`, `z`},
		{`<p>1 &lt; 2 &amp; "q"</p>`, `<p>1 &lt; 2 &amp; &#34;q&#34;</p>`},
		{`<p><br></p>`, ``},
		{`   `, ``},
		{`<p> </p><br>`, ``},
		{`<h2>Judul</h2><blockquote>k</blockquote><pre><code>x</code></pre>`, `<h2>Judul</h2><blockquote>k</blockquote><pre><code>x</code></pre>`},
		{`<p>a<br/>b</p>`, `<p>a<br>b</p>`},
		{`<textarea><p>x</p></textarea>y`, `y`},
		{`<form><input value=1>t</form>u`, `u`},
	}
	for _, c := range cases {
		if got := Sanitize(c.in); got != c.want {
			t.Errorf("Sanitize(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestSafeHref(t *testing.T) {
	for _, bad := range []string{"javascript:alert(1)", " javascript:x", "vbscript:x", "data:text/html,x", "//evil.com", "/x", "https://a b", "https://", "mailto:", "http:\\\\evil"} {
		if SafeHref(bad) != "" {
			t.Errorf("SafeHref(%q) allowed", bad)
		}
	}
	for _, ok := range []string{"https://rangka.id", "http://a.b/c?d=e", "mailto:a@b.id"} {
		if SafeHref(ok) != ok {
			t.Errorf("SafeHref(%q) refused", ok)
		}
	}
}

func TestMarkdown(t *testing.T) {
	cases := []struct{ in, want string }{
		{"# Judul\nisi **tebal** dan *miring*.\nbaris dua", "<h2>Judul</h2><p>isi <strong>tebal</strong> dan <em>miring</em>.<br>baris dua</p>"},
		{"- satu\n- dua\n\n1. a\n2. b", "<ul><li>satu</li><li>dua</li></ul><ol><li>a</li><li>b</li></ol>"},
		{"<script>alert(1)</script>", "<p>&lt;script&gt;alert(1)&lt;/script&gt;</p>"},
		{"[a](javascript:alert(1)) [b](https://rangka.id)", `<p>[a](javascript:alert(1)) <a href="https://rangka.id">b</a></p>`},
		{"pakai `a **b**` saja", "<p>pakai <code>a **b**</code> saja</p>"},
		{"```\n<b>x</b>\n```", "<pre><code>&lt;b&gt;x&lt;/b&gt;</code></pre>"},
		{"> kutip\n> dua", "<blockquote><p>kutip<br>dua</p></blockquote>"},
		{"---", "<hr>"},
		{"2 * 3 * 4 dan snake_case_name", "<p>2 * 3 * 4 dan snake_case_name</p>"},
		{"[x](https://a.id/\"onmouseover=\"y)", `<p><a href="https://a.id/&#34;onmouseover=&#34;y">x</a></p>`},
	}
	for _, c := range cases {
		if got := Markdown(c.in); got != c.want {
			t.Errorf("Markdown(%q)\n got %q\nwant %q", c.in, got, c.want)
		}
	}
}

func TestPlain(t *testing.T) {
	for in, want := range map[string]string{
		"": "",
		"<p>Halo <strong>kak</strong>,</p><p>terima&nbsp;kasih</p>": "Halo kak,\nterima kasih",
		"<ul><li>Satu</li><li><em>Dua</em></li><li></li></ul>":      "- Satu\n- Dua",
		"Baris<br>baru": "Baris\nbaru",
		`<a href="https://contoh.id">tautan</a> &amp; &lt;b&gt;`: "tautan & <b>",
		"<p>a</p><script>alert(1)</script><h3>Judul</h3>":        "a\nJudul",
	} {
		if got := Plain(in); got != want {
			t.Errorf("Plain(%q) = %q, want %q", in, got, want)
		}
	}
}
