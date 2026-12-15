package meta

import "fmt"

// validateGallery checks views.gallery and a views.default that names it (contract 0146 §2; rangka_validate.py
// check_gallery). Problems are reported in key order: image, title, sub, then the default.
func validateGallery(add func(level, path, where, code, msg string), p string, m *Model, fields map[string]map[string]any) {
	views := asMap(m.Raw["views"])
	if views == nil {
		return
	}
	g := asMap(views["gallery"])
	if g != nil {
		names := keys(fields)
		field := func(k string) map[string]any {
			x, has := g[k]
			if !has {
				return nil
			}
			n := pyStr(x)
			f, ok := fields[n]
			if !ok {
				add("error", p, "views/gallery/"+k, "unknown_field", fmt.Sprintf(`"%s" is not a field%s`, n, suggest(n, names)))
				return nil
			}
			return f
		}
		if f := field("image"); f != nil {
			if t := str(f, "type"); t != "image" && t != "url" {
				add("error", p, "views/gallery/image", "not_image", fmt.Sprintf(`"%s" is %s; a gallery card's photo comes from an image or url field`, pyStr(f["name"]), pyStr(f["type"])))
			}
		}
		for _, k := range []string{"title", "sub"} {
			f := field(k)
			if f == nil {
				continue
			}
			switch t := str(f, "type"); {
			case noValueType(t):
				add("error", p, "views/gallery/"+k, "no_value_field", noValueMsg(pyStr(f["name"]), t))
			case t == "table":
				add("error", p, "views/gallery/"+k, "bad_card_field", fmt.Sprintf(`"%s" is a table field: it holds rows, not one value for a card's line`, pyStr(f["name"])))
			}
		}
	}
	if views["default"] == "gallery" && g == nil {
		add("warn", p, "views/default", "no_view", "views.default is gallery but the model has no views.gallery; the list opens instead")
	}
}
