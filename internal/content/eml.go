package content

import (
	"bytes"
	"encoding/base64"
	"errors"
	stdhtml "html"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
	"golang.org/x/net/html/charset"
)

const MaxEMLBytes = 22 << 20

var (
	ErrEMLSize     = errors.New("размер файла EML должен быть до 22 МиБ")
	errEMLFormat   = errors.New("не удалось прочитать структуру письма EML")
	errEMLBody     = errors.New("в EML не найден текст письма в HTML или обычном тексте")
	errEMLBodySize = errors.New("текст письма в EML должен занимать до 256 КиБ")
)

type ImportedImage struct {
	ID              uuid.UUID
	Name, MediaType string
	Bytes           []byte
}

type ImportedEML struct {
	Subject, HTML              string
	Images                     []ImportedImage
	Attachments, SkippedImages int
	SubjectShortened           bool
}

type emlPart struct {
	kind, id, location, start, name string
	attachment, imageResource       bool
	text                            string
	binary                          []byte
	problem                         error
	parts                           []*emlPart
}

type emlSelection struct {
	body      *emlPart
	resources map[string]*emlPart
}

type emlReader struct {
	parts       int
	attachments []*emlPart
}

func ImportEML(input io.Reader) (ImportedEML, error) {
	raw, err := io.ReadAll(io.LimitReader(input, MaxEMLBytes+1))
	if err != nil {
		return ImportedEML{}, err
	}
	if len(raw) > MaxEMLBytes {
		return ImportedEML{}, ErrEMLSize
	}
	message, err := mail.ReadMessage(bytes.NewReader(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))))
	if err != nil || len(message.Header) == 0 {
		return ImportedEML{}, errEMLFormat
	}
	decoder := mime.WordDecoder{CharsetReader: charset.NewReaderLabel}
	subject, err := decoder.DecodeHeader(message.Header.Get("Subject"))
	if err != nil {
		return ImportedEML{}, errors.New("не удалось прочитать кодировку темы письма")
	}
	subject = strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, subject))
	result := ImportedEML{Subject: subject}
	if runes := []rune(subject); len(runes) > 200 {
		result.Subject, result.SubjectShortened = strings.TrimSpace(string(runes[:200])), true
	}

	var reader emlReader
	root, err := reader.readPart(message.Header, message.Body, 0)
	if err != nil {
		return ImportedEML{}, err
	}
	selected := root.selectBody()
	if selected.body == nil {
		return ImportedEML{}, errEMLBody
	}
	if selected.body.problem != nil {
		return ImportedEML{}, selected.body.problem
	}
	source := selected.body.text
	if selected.body.kind == "text/plain" {
		text := strings.ReplaceAll(stdhtml.EscapeString(source), "\r\n", "\n")
		source = "<p>" + strings.ReplaceAll(text, "\n", "<br>\n") + "</p>"
	}
	used, err := result.prepareBody(source, selected.resources)
	if err != nil {
		return ImportedEML{}, err
	}
	for _, part := range reader.attachments {
		if !used[part] {
			result.Attachments++
		}
	}
	return result, nil
}

type emlHeader interface{ Get(string) string }

func (r *emlReader) readPart(header emlHeader, input io.Reader, depth int) (*emlPart, error) {
	r.parts++
	if depth > 16 || r.parts > 128 {
		return nil, errors.New("в EML слишком много частей или уровней вложенности")
	}
	kind, params := "text/plain", map[string]string(nil)
	if value := header.Get("Content-Type"); value != "" {
		var err error
		kind, params, err = mime.ParseMediaType(value)
		if err != nil {
			return nil, errEMLFormat
		}
	}
	disposition, attributes, _ := mime.ParseMediaType(header.Get("Content-Disposition"))
	part := &emlPart{
		kind: kind, id: emlID(header.Get("Content-ID")), location: strings.TrimSpace(header.Get("Content-Location")),
		start: emlID(params["start"]), name: attributes["filename"],
	}
	if part.name == "" {
		part.name = params["name"]
	}
	part.attachment = disposition == "attachment" || (part.name != "" && disposition != "inline")
	part.imageResource = (strings.HasPrefix(kind, "image/") || kind == "application/octet-stream") &&
		(part.id != "" || part.location != "")
	if part.attachment || (!strings.HasPrefix(kind, "multipart/") && kind != "text/plain" && kind != "text/html") {
		r.attachments = append(r.attachments, part)
	}
	if part.attachment && !part.imageResource {
		return part, nil
	}

	encoded, err := emlTransferReader(header.Get("Content-Transfer-Encoding"), input)
	if err != nil {
		// An unrelated MIME attachment may use an encoding we do not support.
		part.problem = err
	} else if strings.HasPrefix(kind, "multipart/") && kind != "multipart/digest" {
		if params["boundary"] == "" {
			return nil, errEMLFormat
		}
		children := multipart.NewReader(encoded, params["boundary"])
		for {
			child, err := children.NextRawPart()
			if err == io.EOF {
				break
			}
			if err != nil {
				return nil, errEMLFormat
			}
			entity, err := r.readPart(child.Header, child, depth+1)
			if err != nil {
				return nil, err
			}
			part.parts = append(part.parts, entity)
		}
	} else if kind == "text/plain" || kind == "text/html" {
		part.text, part.problem = emlText(encoded, params["charset"], kind)
	} else if part.imageResource {
		part.binary, part.problem = io.ReadAll(io.LimitReader(encoded, MaxImageBytes+1))
	}
	return part, nil
}

func emlTransferReader(value string, input io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "7bit", "8bit", "binary":
		return input, nil
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, input), nil
	case "quoted-printable":
		return quotedprintable.NewReader(input), nil
	}
	return nil, errors.New("формат кодирования части EML не поддерживается")
}

func emlText(input io.Reader, label, kind string) (string, error) {
	var err error
	if label != "" {
		input, err = charset.NewReaderLabel(label, input)
		if err != nil {
			return "", errors.New("кодировка текста EML не поддерживается")
		}
	}
	raw, err := io.ReadAll(io.LimitReader(input, MaxBody+1))
	if err != nil {
		return "", errEMLFormat
	}
	if len(raw) > MaxBody {
		return "", errEMLBodySize
	}
	if label == "" && kind == "text/html" && !utf8.Valid(raw) {
		decoded, err := charset.NewReader(bytes.NewReader(raw), "")
		if err != nil {
			return "", errEMLFormat
		}
		return emlText(decoded, "utf-8", kind)
	}
	if !utf8.Valid(raw) {
		return "", errors.New("кодировка текста EML не поддерживается")
	}
	return strings.TrimPrefix(string(raw), "\ufeff"), nil
}

func emlID(value string) string {
	return strings.Trim(strings.TrimSpace(value), "<>")
}

func (p *emlPart) selectBody() emlSelection {
	if p.attachment {
		return emlSelection{}
	}
	switch p.kind {
	case "text/html", "text/plain":
		return emlSelection{body: p}
	case "multipart/alternative":
		var best emlSelection
		for _, child := range p.parts {
			candidate := child.selectBody()
			if candidate.body != nil && emlBodyRank(candidate.body) >= emlBodyRank(best.body) {
				best = candidate
			}
		}
		return best
	default:
		var selected emlSelection
		var root *emlPart
		for _, child := range p.parts {
			if p.start != "" && child.id == p.start {
				selected, root = child.selectBody(), child
				break
			}
		}
		if selected.body == nil {
			for _, child := range p.parts {
				selected = child.selectBody()
				if selected.body != nil {
					root = child
					break
				}
			}
		}
		if selected.body == nil {
			return selected
		}
		if selected.resources == nil {
			selected.resources = make(map[string]*emlPart)
		}
		for _, child := range p.parts {
			if child != root && child.imageResource {
				if child.id != "" {
					key := "cid:" + child.id
					if selected.resources[key] == nil {
						selected.resources[key] = child
					}
				}
				if child.location != "" && selected.resources[child.location] == nil {
					selected.resources[child.location] = child
				}
			}
		}
		return selected
	}
}

func emlBodyRank(p *emlPart) int {
	if p == nil {
		return 0
	}
	if p.problem != nil || strings.TrimSpace(p.text) == "" {
		return 1
	}
	if p.kind == "text/html" {
		return 3
	}
	return 2
}

func (result *ImportedEML) prepareBody(source string, resources map[string]*emlPart) (map[*emlPart]bool, error) {
	document, err := html.Parse(strings.NewReader(source))
	if err != nil {
		return nil, errEMLFormat
	}
	candidates := make(map[*emlPart]ImportedImage)
	referenced := make(map[*emlPart]bool)
	var available []ImportedImage
	for node := range document.Descendants() {
		if node.DataAtom != atom.Img {
			continue
		}
		for i := range node.Attr {
			if node.Attr[i].Key != "src" {
				continue
			}
			value := strings.TrimSpace(node.Attr[i].Val)
			key := value
			if len(value) >= 4 && strings.EqualFold(value[:4], "cid:") {
				unescaped, err := url.PathUnescape(value[4:])
				if err == nil {
					key = "cid:" + emlID(unescaped)
				}
			}
			part := resources[key]
			if part == nil {
				if value != "" && !webURL(value) {
					node.Attr[i].Val = ""
					result.SkippedImages++
				}
				break
			}
			referenced[part] = true
			image, seen := candidates[part]
			if !seen {
				image = emlImage(part)
				candidates[part] = image
				if image.ID != uuid.Nil {
					available = append(available, image)
				}
			}
			if image.ID == uuid.Nil {
				node.Attr[i].Val = ""
				result.SkippedImages++
			} else {
				node.Attr[i].Val = "/images/" + image.ID.String()
			}
			break
		}
	}
	if len(available) > MaxImages {
		return nil, errors.New("в письме может быть до пяти встроенных изображений")
	}

	// Preserve the head until Render inlines its supported styles.
	var htmlSource bytes.Buffer
	if err := html.Render(&htmlSource, document); err != nil {
		return nil, errEMLFormat
	}
	body, err := Render("html", htmlSource.String())
	if err != nil {
		return nil, err
	}
	if body.Text == "" && !body.HasImage {
		return nil, errEMLBody
	}
	if len(body.HTML) > MaxBody {
		return nil, errEMLBodySize
	}
	result.HTML = body.HTML
	for _, id := range body.Images {
		for _, image := range available {
			if image.ID == id {
				result.Images = append(result.Images, image)
				break
			}
		}
	}
	return referenced, nil
}

func emlImage(part *emlPart) ImportedImage {
	if part.problem != nil || len(part.binary) > MaxImageBytes {
		return ImportedImage{}
	}
	mediaType := ImageMediaType(part.binary)
	if mediaType == "" {
		return ImportedImage{}
	}
	name := part.name
	if name == "" {
		name = "Изображение из EML." + strings.TrimPrefix(mediaType, "image/")
	}
	return ImportedImage{ID: uuid.New(), Name: ImageName(name), MediaType: mediaType, Bytes: part.binary}
}
