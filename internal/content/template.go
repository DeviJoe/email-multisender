package content

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	htmltemplate "html/template"
	"io"
	"strings"
	texttemplate "text/template"
	"text/template/parse"
)

const MaxVariables = 32 << 10

// Expand fills in the subject and body. Saving can check syntax without requiring values yet.
func Expand(format, subject, body, variables string, validateOnly bool) (string, string, error) {
	if len(variables) > MaxVariables {
		return "", "", errors.New("переменные должны занимать до 32 КиБ")
	}
	values := map[string]any{}
	if strings.TrimSpace(variables) != "" {
		decoder := json.NewDecoder(strings.NewReader(variables))
		decoder.UseNumber()
		if err := decoder.Decode(&values); err != nil || values == nil || decoder.Decode(new(any)) != io.EOF {
			return "", "", errors.New("переменные должны быть одним JSON-объектом")
		}
		if err := normalizeValues(values, 0); err != nil {
			return "", "", err
		}
	}
	title, err := expandTemplate("тема", subject, false, 2048, values, validateOnly)
	if err != nil {
		return "", "", err
	}
	message, err := expandTemplate("письмо", body, format == "html", MaxBody, values, validateOnly)
	return title, message, err
}

func normalizeValues(value any, depth int) error {
	if depth > 16 {
		return errors.New("переменные могут содержать до 16 уровней вложенности")
	}
	normalize := func(child any) (any, error) {
		if number, ok := child.(json.Number); ok {
			if whole, err := number.Int64(); err == nil {
				return whole, nil
			}
			decimal, err := number.Float64()
			if err != nil {
				return nil, errors.New("число в переменных выходит за допустимый диапазон")
			}
			return decimal, nil
		}
		return child, normalizeValues(child, depth+1)
	}
	switch items := value.(type) {
	case map[string]any:
		for key, child := range items {
			normalized, err := normalize(child)
			if err != nil {
				return err
			}
			items[key] = normalized
		}
	case []any:
		for index, child := range items {
			normalized, err := normalize(child)
			if err != nil {
				return err
			}
			items[index] = normalized
		}
	}
	return nil
}

type templateOutput struct {
	buffer bytes.Buffer
	limit  int
}

func (out *templateOutput) Write(value []byte) (int, error) {
	if len(value) > out.limit-out.buffer.Len() {
		return 0, errors.New("результат шаблона слишком большой")
	}
	return out.buffer.Write(value)
}

func expandTemplate(name, source string, html bool, limit int, values map[string]any, validateOnly bool) (string, error) {
	if len(source) > limit {
		return "", fmt.Errorf("%s: шаблон слишком большой", name)
	}
	steps := 10000
	functions := texttemplate.FuncMap{"limitIteration": func() (string, error) {
		steps--
		if steps < 0 {
			return "", errors.New("слишком много итераций в шаблоне")
		}
		return "", nil
	}}
	tmpl, err := texttemplate.New(name).Funcs(functions).Option("missingkey=error").Parse(source)
	if err != nil {
		return "", err
	}
	if len(tmpl.Templates()) != 1 {
		return "", errors.New("именованные шаблоны и блоки недоступны")
	}
	guard := texttemplate.Must(texttemplate.New("guard").Funcs(functions).Parse("{{limitIteration}}"))
	if err := limitTemplate(tmpl.Tree.Root, guard.Tree.Root.Nodes[0], 0); err != nil {
		return "", err
	}
	if validateOnly {
		return "", nil
	}
	out := &templateOutput{limit: limit}
	if html {
		safe, err := htmltemplate.New(name).Funcs(functions).Option("missingkey=error").AddParseTree(name, tmpl.Tree)
		if err != nil {
			return "", err
		}
		return out.StringAfter(safe.Execute(out, values))
	}
	return out.StringAfter(tmpl.Execute(out, values))
}

func (out *templateOutput) StringAfter(err error) (string, error) {
	if err != nil {
		return "", err
	}
	return out.buffer.String(), nil
}

// Insert a step at the start of each range iteration, including loops that write nothing.
func limitTemplate(node parse.Node, guard parse.Node, depth int) error {
	if depth > 128 {
		return errors.New("слишком много вложенных конструкций в шаблоне")
	}
	visit := func(child parse.Node) error { return limitTemplate(child, guard, depth+1) }
	branch := func(value parse.BranchNode) error {
		if err := visit(value.Pipe); err != nil {
			return err
		}
		if err := visit(value.List); err != nil {
			return err
		}
		return visit(value.ElseList)
	}
	switch item := node.(type) {
	case *parse.ListNode:
		if item != nil {
			for _, child := range item.Nodes {
				if err := visit(child); err != nil {
					return err
				}
			}
		}
	case *parse.IfNode:
		return branch(item.BranchNode)
	case *parse.WithNode:
		return branch(item.BranchNode)
	case *parse.RangeNode:
		if err := branch(item.BranchNode); err != nil {
			return err
		}
		item.List.Nodes = append([]parse.Node{guard.Copy()}, item.List.Nodes...)
	case *parse.ActionNode:
		return visit(item.Pipe)
	case *parse.PipeNode:
		for _, command := range item.Cmds {
			for _, arg := range command.Args {
				if err := visit(arg); err != nil {
					return err
				}
			}
		}
	case *parse.ChainNode:
		return visit(item.Node)
	case *parse.TemplateNode:
		return errors.New("вызов именованных шаблонов недоступен")
	case *parse.IdentifierNode:
		switch item.Ident {
		case "printf", "print", "println", "html", "js", "urlquery", "call":
			return fmt.Errorf("функция %s недоступна", item.Ident)
		}
	}
	return nil
}
