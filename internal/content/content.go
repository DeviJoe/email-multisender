package content

import (
	"bytes"
	"errors"
	"fmt"
	"net/mail"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/microcosm-cc/bluemonday"
	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/extension"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

const MaxBody = 256 << 10
const MaxImages = 5
const MaxImageBytes = 3 << 20

var usernamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{2,63}$`)
var digits = regexp.MustCompile(`^[0-9]{1,4}%?$`)
var safeCSS = regexp.MustCompile(`^[a-zA-Z0-9 .,%#'"()/-]{1,160}$`)
var sanitizer = newSanitizer()
var markdown = goldmark.New(goldmark.WithExtensions(extension.GFM))

func ValidUsername(value string) bool {
	return usernamePattern.MatchString(value)
}

func ValidHeader(value string, length int) bool {
	return utf8.ValidString(value) && utf8.RuneCountInString(value) <= length && strings.IndexFunc(value, unicode.IsControl) < 0
}

func Addresses(value string) ([]string, error) {
	result := make([]string, 0)
	seen := make(map[string]bool)
	for _, part := range strings.FieldsFunc(value, func(r rune) bool {
		return unicode.IsSpace(r) || r == ',' || r == ';'
	}) {
		address := strings.ToLower(part)
		parsed, err := mail.ParseAddress(address)
		if err != nil || parsed.Address != address || parsed.Name != "" || !ascii(address) ||
			len(address) > 254 || !strings.Contains(address, "@") {
			return nil, fmt.Errorf("проверьте адрес «%.120s»", part)
		}
		if !seen[address] {
			result = append(result, address)
			seen[address] = true
		}
		if len(result) > 10000 {
			return nil, errors.New("можно указать до 10 000 адресов")
		}
	}
	return result, nil
}

func ascii(value string) bool {
	for _, r := range value {
		if r < 33 || r > 126 {
			return false
		}
	}
	return true
}

func newSanitizer() *bluemonday.Policy {
	p := bluemonday.NewPolicy()
	p.AllowElements("div", "span", "p", "br", "hr", "strong", "b", "em", "i", "s", "del", "u",
		"blockquote", "pre", "code", "h1", "h2", "h3", "h4", "h5", "h6", "ul", "ol", "li",
		"table", "thead", "tbody", "tfoot", "tr", "td", "th", "caption", "center", "sup", "sub")
	p.RequireParseableURLs(true)
	p.AllowURLSchemes("https", "http", "mailto")
	p.AllowRelativeURLs(true)
	p.AllowAttrs("href", "title").OnElements("a")
	p.AllowAttrs("src", "alt", "title").OnElements("img")
	p.AllowAttrs("width", "height", "cellpadding", "cellspacing", "border", "colspan", "rowspan").
		Matching(digits).OnElements("img", "table", "td", "th")
	p.AllowAttrs("align", "valign", "role").Matching(regexp.MustCompile(`^[a-zA-Z-]{1,16}$`)).
		OnElements("table", "tr", "td", "th", "p", "div", "img")
	p.AllowStyles("color", "background-color", "font-family", "font-size", "font-style", "font-weight",
		"line-height", "letter-spacing", "text-align", "text-decoration", "vertical-align", "white-space",
		"width", "min-width", "max-width", "height", "max-height", "display",
		"margin", "margin-top", "margin-right", "margin-bottom", "margin-left",
		"padding", "padding-top", "padding-right", "padding-bottom", "padding-left",
		"border", "border-top", "border-right", "border-bottom", "border-left",
		"border-color", "border-width", "border-style", "border-radius", "border-collapse").
		MatchingHandler(func(value string) bool {
			lower := strings.ToLower(value)
			return safeCSS.MatchString(value) && !strings.Contains(lower, "url") && !strings.Contains(lower, "expression")
		}).Globally()
	return p
}

type Body struct {
	HTML     string
	Text     string
	Images   []uuid.UUID
	HasImage bool
}

func Render(format, source string) (Body, error) {
	if len(source) > MaxBody || !utf8.ValidString(source) || strings.ContainsRune(source, 0) {
		return Body{}, errors.New("текст письма должен быть в UTF-8 и не больше 256 КиБ")
	}
	switch format {
	case "markdown":
		var rendered bytes.Buffer
		if err := markdown.Convert([]byte(source), &rendered); err != nil {
			return Body{}, err
		}
		source = rendered.String()
	case "html":
		if strings.Contains(strings.ToLower(source), "<style") {
			inlined, err := inlineEmailStyles(source)
			if err != nil {
				return Body{}, err
			}
			source = inlined
		}
	default:
		return Body{}, errors.New("выберите Markdown или HTML")
	}
	nodes, err := fragment(sanitizer.Sanitize(source))
	if err != nil {
		return Body{}, err
	}
	var output, plain bytes.Buffer
	var images []uuid.UUID
	var hasImage bool
	seen := make(map[uuid.UUID]bool)
	for _, node := range nodes {
		visit(node, func(node *html.Node) {
			switch node.DataAtom {
			case atom.Img:
				filterURL(node, "src", collectImage)
				src := attribute(node, "src")
				hasImage = hasImage || src != ""
				if id := imageID(src); id != uuid.Nil && !seen[id] {
					seen[id] = true
					images = append(images, id)
				}
			case atom.A:
				filterURL(node, "href", func(value string) bool {
					return webURL(value) || strings.HasPrefix(strings.ToLower(value), "mailto:")
				})
			}
		})
		textContent(node, &plain)
		if err := html.Render(&output, node); err != nil {
			return Body{}, err
		}
	}
	if len(images) > MaxImages {
		return Body{}, errors.New("в письмо можно вставить до пяти загруженных изображений")
	}
	return Body{HTML: output.String(), Text: strings.TrimSpace(plain.String()), Images: images, HasImage: hasImage}, nil
}

func fragment(source string) ([]*html.Node, error) {
	return html.ParseFragment(strings.NewReader(source), &html.Node{Type: html.ElementNode, Data: "div", DataAtom: atom.Div})
}

func attribute(node *html.Node, key string) string {
	for _, attr := range node.Attr {
		if attr.Key == key {
			return attr.Val
		}
	}
	return ""
}

func filterURL(node *html.Node, key string, allowed func(string) bool) {
	for index, attr := range node.Attr {
		if attr.Key == key && !allowed(attr.Val) {
			node.Attr = append(node.Attr[:index], node.Attr[index+1:]...)
			return
		}
	}
}

func imageID(value string) uuid.UUID {
	token, ok := strings.CutPrefix(value, "/images/")
	if !ok {
		return uuid.Nil
	}
	id, err := uuid.Parse(token)
	if err != nil || id.String() != token {
		return uuid.Nil
	}
	return id
}

func collectImage(value string) bool {
	return imageID(value) != uuid.Nil || webURL(value)
}

func webURL(value string) bool {
	lower := strings.ToLower(value)
	return strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://")
}

func visit(node *html.Node, apply func(*html.Node)) {
	apply(node)
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		visit(child, apply)
	}
}

func textContent(node *html.Node, output *bytes.Buffer) {
	if node.Type == html.TextNode {
		output.WriteString(node.Data)
		return
	}
	if node.DataAtom == atom.Img {
		output.WriteString(attribute(node, "alt"))
	}
	for child := node.FirstChild; child != nil; child = child.NextSibling {
		textContent(child, output)
	}
	switch node.DataAtom {
	case atom.Br, atom.P, atom.Div, atom.Tr, atom.Li, atom.Pre, atom.H1, atom.H2, atom.H3, atom.H4, atom.H5, atom.H6:
		output.WriteByte('\n')
	case atom.Th, atom.Td:
		output.WriteByte('\t')
	}
}

// RewriteImageSources replaces available library images and removes sources for deleted images.
func RewriteImageSources(source string, available map[uuid.UUID]string) (string, error) {
	nodes, err := fragment(source)
	if err != nil {
		return "", err
	}
	var output bytes.Buffer
	for _, node := range nodes {
		visit(node, func(node *html.Node) {
			if node.DataAtom != atom.Img {
				return
			}
			for index, attr := range node.Attr {
				if id := imageID(attr.Val); attr.Key == "src" && id != uuid.Nil {
					if replacement, ok := available[id]; ok {
						node.Attr[index].Val = replacement
					} else {
						node.Attr = append(node.Attr[:index], node.Attr[index+1:]...)
					}
					return
				}
			}
		})
		if err := html.Render(&output, node); err != nil {
			return "", err
		}
	}
	return output.String(), nil
}

func ContentID(id uuid.UUID) string {
	return id.String() + "@inline.vrnctf.ru"
}

var imageReference = regexp.MustCompile(`(?:^|[\s("'=])/images/([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b`)

// ImageReferences also finds images in template branches which are not currently rendered.
func ImageReferences(sources ...string) []uuid.UUID {
	seen := make(map[uuid.UUID]bool)
	var ids []uuid.UUID
	for _, source := range sources {
		for _, match := range imageReference.FindAllStringSubmatch(source, -1) {
			id := uuid.MustParse(match[1])
			if !seen[id] && id != uuid.Nil {
				seen[id] = true
				ids = append(ids, id)
			}
		}
	}
	return ids
}
