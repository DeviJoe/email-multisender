package content

import (
	"bytes"
	"errors"
	"fmt"
	"sort"
	"strings"

	"github.com/andybalholm/cascadia"
	"github.com/aymerick/douceur/css"
	"github.com/aymerick/douceur/parser"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

type inlineRule struct {
	selector     cascadia.Sel
	specificity  cascadia.Specificity
	declarations string
}

func inlineEmailStyles(source string) (string, error) {
	doc, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return "", err
	}
	var cssSource strings.Builder
	var body *html.Node
	for node := range doc.Descendants() {
		switch node.DataAtom {
		case atom.Body:
			body = node
		case atom.Style:
			media := strings.TrimSpace(attribute(node, "media"))
			if media != "" && !strings.EqualFold(media, "all") {
				continue
			}
			for child := node.FirstChild; child != nil; child = child.NextSibling {
				cssSource.WriteString(child.Data)
			}
			cssSource.WriteByte('\n')
		}
	}
	if cssSource.Len() == 0 || body == nil {
		return source, nil
	}
	if cssSource.Len() > 32<<10 {
		return "", errors.New("таблица стилей должна занимать до 32 КиБ")
	}
	rules, err := parseEmailRules(cssSource.String())
	if err != nil {
		return "", err
	}

	added := 0
	for node := range doc.Descendants() {
		if node.Type != html.ElementNode || node.DataAtom == atom.Style {
			continue
		}
		var style strings.Builder
		for _, rule := range rules {
			if rule.selector.Match(node) {
				style.WriteString(rule.declarations)
			}
		}
		if style.Len() == 0 {
			continue
		}
		added += style.Len()
		if added > MaxBody {
			return "", errors.New("HTML после применения таблицы стилей слишком большой")
		}
		for index := range node.Attr {
			if node.Attr[index].Key == "style" {
				style.WriteString(node.Attr[index].Val)
				node.Attr[index].Val = style.String()
				style.Reset()
				break
			}
		}
		if style.Len() != 0 {
			node.Attr = append(node.Attr, html.Attribute{Key: "style", Val: style.String()})
		}
	}

	var out bytes.Buffer
	if style := attribute(body, "style"); style != "" {
		body.Data, body.DataAtom = "div", atom.Div
		body.Attr = []html.Attribute{{Key: "style", Val: style}}
		err = html.Render(&out, body)
	} else {
		for child := range body.ChildNodes() {
			if err = html.Render(&out, child); err != nil {
				break
			}
		}
	}
	return out.String(), err
}

func parseEmailRules(source string) ([]inlineRule, error) {
	sheet, err := parser.Parse(source)
	if err != nil {
		return nil, errors.New("не удалось прочитать таблицу стилей CSS")
	}
	var rules []inlineRule
	for _, rule := range sheet.Rules {
		// Static email styles can be applied without loading external stylesheets.
		if rule.Kind != css.QualifiedRule || len(rule.Declarations) == 0 {
			continue
		}
		var declarations strings.Builder
		for _, declaration := range rule.Declarations {
			declarations.WriteString(declaration.String())
		}
		if len(rule.Selectors) == 0 || len(rules)+len(rule.Selectors) > 128 {
			return nil, errors.New("в таблице стилей можно использовать до 128 селекторов")
		}
		for _, value := range rule.Selectors {
			if len(value) > 250 {
				return nil, errors.New("селектор CSS должен содержать до 250 байт")
			}
			selector, err := cascadia.Parse(value)
			if err != nil {
				return nil, fmt.Errorf("некорректный селектор CSS «%.80s»", value)
			}
			rules = append(rules, inlineRule{selector, selector.Specificity(), declarations.String()})
		}
	}
	sort.SliceStable(rules, func(i, j int) bool {
		return rules[i].specificity.Less(rules[j].specificity)
	})
	return rules, nil
}
