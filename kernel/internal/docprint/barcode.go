package docprint

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"html/template"
	"image"
	"image/color"
	"image/png"
	"strings"

	"github.com/rangka-os/rangka-os/kernel/internal/richtext"
)

// code128 holds the bar and space widths of the Code 128 symbols 0 to 106 (106 is the stop, with its final bar).
var code128 = [107]string{
	"212222", "222122", "222221", "121223", "121322", "131222", "122213", "122312", "132212", "221213",
	"221312", "231212", "112232", "122132", "122231", "113222", "123122", "123221", "223211", "221132",
	"221231", "213212", "223112", "312131", "311222", "321122", "321221", "312212", "322112", "322211",
	"212123", "212321", "232121", "111323", "131123", "131321", "112313", "132113", "132311", "211313",
	"231113", "231311", "112133", "112331", "132131", "113123", "113321", "133121", "313121", "211331",
	"231131", "213113", "213311", "213131", "311123", "311321", "331121", "312113", "312311", "332111",
	"314111", "221411", "431111", "111224", "111422", "121124", "121421", "141122", "141221", "112214",
	"112412", "122114", "122411", "142112", "142211", "241211", "221114", "413111", "241112", "134111",
	"111242", "121142", "121241", "114212", "124112", "124211", "411212", "421112", "421211", "212141",
	"214121", "412121", "111143", "111341", "131141", "114113", "114311", "411113", "411311", "113141",
	"114131", "311141", "411131", "211412", "211214", "211232", "2331112",
}

const code128StartB, code128Stop = 104, 106

// Code128 returns the module pattern of s in Code 128 set B (true = bar), with the start, check and stop symbols
// and no quiet zone. ok is false for an empty value, more than 80 characters or a character outside space to ~.
func Code128(s string) (modules []bool, ok bool) {
	if s == "" || len(s) > 80 {
		return nil, false
	}
	syms := []int{code128StartB}
	sum := code128StartB
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < ' ' || c > '~' {
			return nil, false
		}
		v := int(c - ' ')
		syms = append(syms, v)
		sum += v * (i + 1)
	}
	syms = append(syms, sum%103, code128Stop)
	for _, sym := range syms {
		for j, w := range code128[sym] {
			for k := 0; k < int(w-'0'); k++ {
				modules = append(modules, j%2 == 0)
			}
		}
	}
	return modules, true
}

// Barcode returns a PNG data URI of the Code 128 barcode of v (contract 0111 §8), for <img src> in a print format.
// A value Code128 cannot encode gives "" (the template then shows no image).
func Barcode(v any) template.URL {
	if v == nil {
		return ""
	}
	mods, ok := Code128(strings.TrimSpace(fmt.Sprint(v)))
	if !ok {
		return ""
	}
	const scale, height, quiet = 2, 60, 10
	w := (len(mods) + 2*quiet) * scale
	img := image.NewGray(image.Rect(0, 0, w, height))
	for i := range img.Pix {
		img.Pix[i] = 0xff
	}
	for i, bar := range mods {
		if !bar {
			continue
		}
		for x := (quiet + i) * scale; x < (quiet+i+1)*scale; x++ {
			for y := 0; y < height; y++ {
				img.SetGray(x, y, color.Gray{})
			}
		}
	}
	var b bytes.Buffer
	if err := png.Encode(&b, img); err != nil {
		return ""
	}
	return template.URL("data:image/png;base64," + base64.StdEncoding.EncodeToString(b.Bytes()))
}

// RichText is a richtext field's value sanitised again (contract 0111 §3), as HTML for a print format.
func RichText(v any) template.HTML {
	if v == nil {
		return ""
	}
	return template.HTML(richtext.Sanitize(fmt.Sprint(v))) // Sanitize keeps only the allow list
}

// MarkdownHTML is a markdown field's value as HTML for a print format: the text escaped first, then the subset applied.
func MarkdownHTML(v any) template.HTML {
	if v == nil {
		return ""
	}
	return template.HTML(richtext.Markdown(fmt.Sprint(v))) // Markdown escapes the text before any markup
}
