package content

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/net/html"
)

const FontPrefix = "ems-font-"

func styleFontIDs(node *html.Node) []uuid.UUID {
	var ids []uuid.UUID
	for declaration := range strings.SplitSeq(attribute(node, "style"), ";") {
		property, value, _ := strings.Cut(declaration, ":")
		if !strings.EqualFold(strings.TrimSpace(property), "font-family") {
			continue
		}
		for family := range strings.SplitSeq(value, ",") {
			family = strings.Trim(strings.TrimSpace(family), "\"'")
			if id, ok := strings.CutPrefix(family, FontPrefix); ok {
				if parsed, err := uuid.Parse(id); err == nil && parsed.String() == id {
					ids = append(ids, parsed)
				}
			}
		}
	}
	return ids
}

func FontReferences(source string) ([]uuid.UUID, error) {
	if !strings.Contains(source, FontPrefix) {
		return nil, nil
	}
	nodes, err := fragment(source)
	if err != nil {
		return nil, err
	}
	var fonts []uuid.UUID
	seen := make(map[uuid.UUID]bool)
	for _, node := range nodes {
		visit(node, func(node *html.Node) {
			for _, id := range styleFontIDs(node) {
				if !seen[id] {
					fonts = append(fonts, id)
					seen[id] = true
				}
			}
		})
	}
	return fonts, nil
}

func FontStyle(ids []uuid.UUID, baseURL string) string {
	if len(ids) == 0 {
		return ""
	}
	var css strings.Builder
	css.WriteString("<style>")
	for _, id := range ids {
		path := "/fonts/file/" + id.String()
		if baseURL != "" {
			path, _ = url.JoinPath(baseURL, "fonts", "public", id.String())
		}
		fmt.Fprintf(&css, `@font-face{font-family:%s%s;src:url(%q);font-display:swap}`, FontPrefix, id, path)
	}
	css.WriteString("</style>")
	return css.String()
}
