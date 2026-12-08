package content

import (
	"strings"
	"testing"
)

func TestExpandTemplate(t *testing.T) {
	subject, body, err := Expand("html", "{{.Person.Name}} · {{.Count}}",
		`{{if and .Show (eq .Count 2)}}{{range .Items}}<p>{{.}}</p>{{end}}{{end}}`,
		`{"Person":{"Name":"Анна"},"Show":true,"Count":2,"Items":["<script>","второй"]}`, false)
	if err != nil || subject != "Анна · 2" || body != "<p>&lt;script&gt;</p><p>второй</p>" {
		t.Fatalf("subject=%q body=%q error=%v", subject, body, err)
	}
	if _, _, err := Expand("markdown", "{{.Missing}}", "", "{}", true); err != nil {
		t.Fatal(err)
	}
}

func TestExpandLimits(t *testing.T) {
	for _, test := range []struct {
		name, source, values string
	}{
		{"missing key", "{{.Missing}}", "{}"},
		{"non-object values", "body", "[]"},
		{"trailing data", "body", "{} {}"},
		{"recursive template", `{{template "письмо" .}}`, "{}"},
		{"large format width", `{{printf "%999999999s" "a"}}`, "{}"},
		{"growing variable", `{{$s := "a"}}{{range 100}}{{$s = print $s $s}}{{end}}`, "{}"},
		{"empty nested loop", "{{range 1000}}{{range 1000}}{{continue}}{{end}}{{end}}", "{}"},
		{"output size cap", "{{range 400}}{{$.Text}}{{end}}", `{"Text":"` + strings.Repeat("x", 1000) + `"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			if _, _, err := Expand("markdown", "", test.source, test.values, false); err == nil {
				t.Fatal("expected an error")
			}
		})
	}
}

func TestImageReferences(t *testing.T) {
	const id = "11b134e9-240d-4581-9af0-38556cb76c5e"
	refs := ImageReferences("![Пример](/images/"+id+")", `{"url":"/images/`+id+`"}`,
		"https://example.org/images/22b134e9-240d-4581-9af0-38556cb76c5e")
	if len(refs) != 1 || refs[0].String() != id {
		t.Fatalf("references: %v", refs)
	}
}
