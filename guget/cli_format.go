package main

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"text/template"
	"text/template/parse"

	"github.com/nulifyer/guget/internal/logging"
	"golang.org/x/term"
)

// cliFormatKind is the rendering mode selected by --format.
type cliFormatKind int

const (
	formatTable cliFormatKind = iota
	formatTSV
	formatJSON
	formatJSONL
	formatTemplate
	formatTableTemplate
)

// cliFormatHelp describes --format once for help text and errors.
const cliFormatHelp = "table, tsv, json, jsonl, or a Go template such as '{{.package}}'"

// cliFormat is a parsed --format value. Templates are parsed and checked
// against the command's row fields before any workspace or network work runs.
type cliFormat struct {
	kind     cliFormatKind
	template *template.Template
	// fields holds the field chains a template references outside range and
	// with blocks, so table templates can derive their header row.
	fields [][]string
	// listKeys names the row keys whose JSON value is a list. A row that
	// leaves one out gives the template an empty list, so range still works.
	listKeys map[string]bool
}

func (f cliFormat) String() string {
	switch f.kind {
	case formatTable:
		return "table"
	case formatTSV:
		return "tsv"
	case formatJSON:
		return "json"
	case formatJSONL:
		return "jsonl"
	case formatTableTemplate:
		return "table template"
	default:
		return "template"
	}
}

func (f cliFormat) isTemplate() bool {
	return f.kind == formatTemplate || f.kind == formatTableTemplate
}

// parseCLIFormat accepts the named formats case-insensitively. Anything else
// must be a Go text/template; a "table " prefix renders an aligned table with a
// header row derived from the referenced field names, like docker --format.
func parseCLIFormat(raw string) (cliFormat, error) {
	trimmed := strings.TrimSpace(raw)
	switch strings.ToLower(trimmed) {
	case "table":
		return cliFormat{kind: formatTable}, nil
	case "tsv":
		return cliFormat{kind: formatTSV}, nil
	case "json":
		return cliFormat{kind: formatJSON}, nil
	case "jsonl":
		return cliFormat{kind: formatJSONL}, nil
	}
	kind := formatTemplate
	body := raw
	if len(trimmed) > len("table") && strings.EqualFold(trimmed[:len("table")], "table") && (trimmed[5] == ' ' || trimmed[5] == '\t') {
		kind = formatTableTemplate
		body = strings.TrimLeft(trimmed[len("table"):], " \t")
	}
	if !strings.Contains(body, "{{") {
		return cliFormat{}, fmt.Errorf("invalid --format %q (expected %s)", raw, cliFormatHelp)
	}
	tmpl, err := template.New("format").Funcs(cliTemplateFuncs).Option("missingkey=error").Parse(unescapeTemplate(body))
	if err != nil {
		return cliFormat{}, fmt.Errorf("invalid --format template: %v", err)
	}
	return cliFormat{kind: kind, template: tmpl, fields: templateFields(tmpl)}, nil
}

// defaultCLIFormat chooses table only for a terminal: stdout must be a TTY and
// no --output file may be named. Files and pipes default to TSV.
func defaultCLIFormat(stdout io.Writer, output string) cliFormat {
	if (output == "" || output == "-") && isTerminalWriter(stdout) {
		return cliFormat{kind: formatTable}
	}
	return cliFormat{kind: formatTSV}
}

var isTerminalWriter = func(w io.Writer) bool {
	file, ok := w.(*os.File)
	return ok && term.IsTerminal(int(file.Fd()))
}

// Shell users type \t and \n literally inside single quotes, as with docker.
func unescapeTemplate(body string) string {
	return strings.NewReplacer(`\t`, "\t", `\n`, "\n").Replace(body)
}

// validateTemplateFields rejects references to fields that a command's rows do
// not have, so a typo fails before evaluation or network access.
func (f cliFormat) validateTemplateFields(keys []string) error {
	if !f.isTemplate() || keys == nil {
		return nil
	}
	known := make(map[string]bool, len(keys))
	for _, key := range keys {
		known[key] = true
	}
	for _, chain := range f.fields {
		if !known[chain[0]] {
			sorted := append([]string(nil), keys...)
			sort.Strings(sorted)
			return fmt.Errorf("invalid --format template: unknown field %q (fields: %s)", chain[0], strings.Join(sorted, ", "))
		}
	}
	return nil
}

// validateTemplateSample executes the template once against a sample of the
// command's row, so an error that only execution finds, such as reading a
// field of a string, fails before evaluation, network access, or edits. The
// sample has every JSON key with a zero value of its JSON type, a present
// value for each nullable field, and one element in each list, so range
// bodies run too. Branches the zero values skip are not checked.
func (f cliFormat) validateTemplateSample(row any) error {
	if !f.isTemplate() || row == nil {
		return nil
	}
	if err := f.template.Execute(io.Discard, templateData(sampleJSON(reflect.TypeOf(row), 0))); err != nil {
		return fmt.Errorf("invalid --format template: %v", err)
	}
	return nil
}

var jsonMarshalerType = reflect.TypeFor[json.Marshaler]()

// sampleJSON returns the decoded JSON shape of a value of type t, as
// cliRowMaps decodes it, with zero scalars, present pointers, and one
// element per list.
func sampleJSON(t reflect.Type, depth int) any {
	if depth > 8 {
		return templateNull("")
	}
	if t.Kind() != reflect.Pointer && t.Kind() != reflect.Interface && (t.Implements(jsonMarshalerType) || reflect.PointerTo(t).Implements(jsonMarshalerType)) {
		data, err := json.Marshal(reflect.New(t).Interface())
		if err != nil {
			return templateNull("")
		}
		decoder := json.NewDecoder(bytes.NewReader(data))
		decoder.UseNumber()
		var value any
		if decoder.Decode(&value) != nil {
			return templateNull("")
		}
		return value
	}
	switch t.Kind() {
	case reflect.Pointer:
		return sampleJSON(t.Elem(), depth+1)
	case reflect.Struct:
		fields := make(map[string]any)
		addSampleFields(fields, t, depth)
		return fields
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 {
			return ""
		}
		return []any{sampleJSON(t.Elem(), depth+1)}
	case reflect.Map:
		return map[string]any{}
	case reflect.String, reflect.Interface:
		return ""
	case reflect.Bool:
		return false
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64,
		reflect.Float32, reflect.Float64:
		return json.Number("0")
	}
	return templateNull("")
}

func addSampleFields(fields map[string]any, t reflect.Type, depth int) {
	for i := range t.NumField() {
		field := t.Field(i)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "-" || (!field.IsExported() && !field.Anonymous) {
			continue
		}
		if field.Anonymous && name == "" {
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if embedded.Kind() == reflect.Struct {
				addSampleFields(fields, embedded, depth)
				continue
			}
		}
		if name == "" {
			name = field.Name
		}
		fields[name] = sampleJSON(field.Type, depth+1)
	}
}

func templateFields(tmpl *template.Template) [][]string {
	var fields [][]string
	var walk func(parse.Node)
	walkPipe := func(pipe *parse.PipeNode) {
		if pipe == nil {
			return
		}
		for _, command := range pipe.Cmds {
			for _, arg := range command.Args {
				walk(arg)
			}
		}
	}
	walk = func(node parse.Node) {
		switch n := node.(type) {
		case *parse.ListNode:
			if n == nil {
				return
			}
			for _, child := range n.Nodes {
				walk(child)
			}
		case *parse.ActionNode:
			walkPipe(n.Pipe)
		case *parse.FieldNode:
			fields = append(fields, append([]string(nil), n.Ident...))
		case *parse.PipeNode:
			walkPipe(n)
		case *parse.IfNode:
			walkPipe(n.Pipe)
			walk(n.List)
			walk(n.ElseList)
		case *parse.RangeNode:
			// Dot changes inside range and with bodies; only the pipeline refers
			// to the row itself.
			walkPipe(n.Pipe)
		case *parse.WithNode:
			walkPipe(n.Pipe)
		case *parse.TemplateNode:
			walkPipe(n.Pipe)
		}
	}
	if tmpl.Tree != nil {
		walk(tmpl.Tree.Root)
	}
	return fields
}

// templateNull stands in for JSON null in template data: it prints as empty
// text, is false in conditions, and encodes back to null with the json func.
type templateNull string

func (templateNull) MarshalJSON() ([]byte, error) { return []byte("null"), nil }

// templateHeader is the value every field takes while a table template renders
// its header row. Template funcs pass it through unchanged.
type templateHeader string

var cliTemplateFuncs = template.FuncMap{
	"json": func(value any) (string, error) {
		if header, ok := value.(templateHeader); ok {
			return string(header), nil
		}
		data, err := marshalCLIJSON(value, false)
		if err != nil {
			return "", err
		}
		return strings.TrimSuffix(string(data), "\n"), nil
	},
	"join": func(value any, separator string) string {
		switch v := value.(type) {
		case templateHeader:
			return string(v)
		case []any:
			parts := make([]string, len(v))
			for i, item := range v {
				parts[i] = formatCell(item)
			}
			return strings.Join(parts, separator)
		default:
			return formatCell(value)
		}
	},
	"lower": func(value any) string {
		if header, ok := value.(templateHeader); ok {
			return string(header)
		}
		return strings.ToLower(formatCell(value))
	},
	"upper": func(value any) string {
		return strings.ToUpper(formatCell(value))
	},
}

// cliColumn maps a JSON field to a table or TSV column.
type cliColumn struct {
	Header string
	Key    string
}

// cliResult is everything a command can render. Items are the JSONL lines and
// template rows; Rows feed table and TSV output and default to Items.
type cliResult struct {
	Document any
	Items    any
	Rows     any
	Columns  []cliColumn
	// Base is the workspace directory. Tables show the file paths under it
	// relative to it; TSV, JSON, and templates keep them absolute.
	Base string
}

// tablePathKeys are the row fields that hold a file path.
var tablePathKeys = map[string]bool{"versionOwner": true, "path": true, "projectPath": true}

// tablePath shows path relative to base when it lies inside it.
func tablePath(base, path string) string {
	if base == "" || !filepath.IsAbs(path) {
		return path
	}
	rel, err := filepath.Rel(base, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path
	}
	return rel
}

func renderCLIResult(format cliFormat, noHeaders bool, result cliResult) ([]byte, error) {
	var buffer bytes.Buffer
	switch format.kind {
	case formatJSON:
		data, err := marshalCLIJSON(result.Document, true)
		if err != nil {
			return nil, err
		}
		buffer.Write(data)
	case formatJSONL:
		items, err := cliJSONItems(result.Items)
		if err != nil {
			return nil, err
		}
		for _, item := range items {
			data, err := marshalCLIJSON(item, false)
			if err != nil {
				return nil, err
			}
			buffer.Write(data)
		}
	case formatTable, formatTSV:
		source := result.Rows
		if source == nil {
			source = result.Items
		}
		if format.kind == formatTable {
			source = tableRows(source, result.Base)
		}
		rows, err := cliRowMaps(source)
		if err != nil {
			return nil, err
		}
		if format.kind == formatTable && result.Base != "" {
			for _, row := range rows {
				for key := range tablePathKeys {
					if path, ok := row[key].(string); ok {
						row[key] = tablePath(result.Base, path)
					}
				}
			}
		}
		writeColumns(&buffer, format.kind == formatTSV, noHeaders, result.Columns, rows)
	case formatTemplate, formatTableTemplate:
		rows, err := cliRowMaps(result.Items)
		if err != nil {
			return nil, err
		}
		if err := writeTemplateRows(&buffer, format, noHeaders, rows); err != nil {
			return nil, err
		}
	}
	return []byte(logging.RedactCredentials(buffer.String())), nil
}

func marshalCLIJSON(value any, indent bool) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if indent {
		encoder.SetIndent("", "  ")
	}
	if err := encoder.Encode(value); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

// cliJSONItems returns the elements of a slice of rows without changing them.
func cliJSONItems(items any) ([]json.RawMessage, error) {
	if items == nil {
		return nil, nil
	}
	data, err := json.Marshal(items)
	if err != nil {
		return nil, err
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, fmt.Errorf("render rows: %w", err)
	}
	return raw, nil
}

// cliRowMaps decodes rows into their JSON objects so json, jsonl, table
// columns, and templates share one field vocabulary.
func cliRowMaps(items any) ([]map[string]any, error) {
	raw, err := cliJSONItems(items)
	if err != nil {
		return nil, err
	}
	rows := make([]map[string]any, 0, len(raw))
	for _, item := range raw {
		decoder := json.NewDecoder(bytes.NewReader(item))
		decoder.UseNumber()
		var row map[string]any
		if err := decoder.Decode(&row); err != nil {
			return nil, fmt.Errorf("render rows: %w", err)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// cliRowKeys lists the JSON fields of a row value in document order; rows
// always carry every key.
func cliRowKeys(row any) []string {
	if row == nil {
		return nil
	}
	data, err := json.Marshal(row)
	if err != nil {
		return nil
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil
	}
	keys := []string{}
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return nil
		}
		key, _ := token.(string)
		keys = append(keys, key)
		var skip json.RawMessage
		if err := decoder.Decode(&skip); err != nil {
			return nil
		}
	}
	return keys
}

// cliTemplateKeys lists every JSON key of a row type in document order,
// including keys the row leaves out when empty (omitempty), so a template
// may name them; such a key is null on rows without it.
func cliTemplateKeys(row any) []string {
	t := reflect.TypeOf(row)
	if t != nil && t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == nil || t.Kind() != reflect.Struct {
		return cliRowKeys(row)
	}
	keys := []string{}
	var walk func(reflect.Type)
	walk = func(t reflect.Type) {
		for i := range t.NumField() {
			field := t.Field(i)
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			if name == "-" || (!field.IsExported() && !field.Anonymous) {
				continue
			}
			embedded := field.Type
			if embedded.Kind() == reflect.Pointer {
				embedded = embedded.Elem()
			}
			if field.Anonymous && name == "" && embedded.Kind() == reflect.Struct {
				walk(embedded)
				continue
			}
			keys = append(keys, cmp.Or(name, field.Name))
		}
	}
	walk(t)
	return keys
}

// templateListKeys names the keys of a row type whose JSON value is a list.
func templateListKeys(row any) map[string]bool {
	if row == nil {
		return nil
	}
	sample, ok := sampleJSON(reflect.TypeOf(row), 0).(map[string]any)
	if !ok {
		return nil
	}
	keys := make(map[string]bool)
	for key, value := range sample {
		if _, list := value.([]any); list {
			keys[key] = true
		}
	}
	return keys
}

func formatCell(value any) string {
	switch v := value.(type) {
	case nil, templateNull:
		return ""
	case templateHeader:
		return string(v)
	case string:
		return v
	case json.Number:
		return v.String()
	case bool:
		return strconv.FormatBool(v)
	case []any:
		parts := make([]string, len(v))
		for i, item := range v {
			parts[i] = formatCell(item)
		}
		return strings.Join(parts, ",")
	default:
		data, err := json.Marshal(v)
		if err != nil {
			return fmt.Sprint(v)
		}
		return string(data)
	}
}

var (
	tableCellCleaner = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ")
	tsvCellCleaner   = strings.NewReplacer("\t", " ", "\r\n", " ", "\r", " ", "\n", " ")
)

func writeColumns(w io.Writer, tsv, noHeaders bool, columns []cliColumn, rows []map[string]any) {
	out := w
	var table *tabwriter.Writer
	var aligned bytes.Buffer
	if !tsv {
		table = tabwriter.NewWriter(&aligned, 0, 4, 2, ' ', 0)
		out = table
	}
	if !noHeaders {
		headers := make([]string, len(columns))
		for i, column := range columns {
			headers[i] = column.Header
			if tsv {
				headers[i] = strings.ReplaceAll(column.Header, " ", "_")
			}
		}
		fmt.Fprintln(out, strings.Join(headers, "\t"))
	}
	for _, row := range rows {
		cells := make([]string, len(columns))
		for i, column := range columns {
			if tsv {
				cells[i] = tsvCellCleaner.Replace(formatCell(row[column.Key]))
			} else {
				cells[i] = strings.ReplaceAll(tableCellCleaner.Replace(formatCell(row[column.Key])), "\t", " ")
			}
		}
		fmt.Fprintln(out, strings.Join(cells, "\t"))
	}
	if table != nil {
		table.Flush()
		// A blank last cell would leave the padding of the one before it.
		for _, line := range strings.SplitAfter(aligned.String(), "\n") {
			if trimmed := strings.TrimRight(line, " \n"); trimmed != strings.TrimSuffix(line, "\n") {
				line = trimmed + "\n"
			}
			io.WriteString(w, line)
		}
	}
}

func writeTemplateRows(w io.Writer, format cliFormat, noHeaders bool, rows []map[string]any) error {
	out := w
	var table *tabwriter.Writer
	if format.kind == formatTableTemplate {
		table = tabwriter.NewWriter(w, 0, 4, 2, ' ', 0)
		out = table
		if !noHeaders {
			var header bytes.Buffer
			// A header the template cannot render, for example one that ranges
			// over a field, is omitted rather than failing the command.
			if err := format.template.Execute(&header, headerData(format.fields)); err == nil {
				fmt.Fprintln(out, strings.TrimRight(header.String(), "\n"))
			}
		}
	}
	for _, row := range rows {
		data := templateData(row)
		// A key the row leaves out when empty, such as paths, is an empty
		// list to the template when its JSON type is a list, and null
		// otherwise, as validation accepted it.
		if m, ok := data.(map[string]any); ok {
			for _, chain := range format.fields {
				if _, present := m[chain[0]]; present {
					continue
				}
				if format.listKeys[chain[0]] {
					m[chain[0]] = []any{}
				} else {
					m[chain[0]] = templateNull("")
				}
			}
		}
		var line bytes.Buffer
		if err := format.template.Execute(&line, data); err != nil {
			return fmt.Errorf("render --format template: %v", err)
		}
		fmt.Fprintln(out, strings.TrimRight(line.String(), "\n"))
	}
	if table != nil {
		return table.Flush()
	}
	return nil
}

func headerData(fields [][]string) map[string]any {
	data := make(map[string]any)
	for _, chain := range fields {
		current := data
		for i, ident := range chain {
			if i == len(chain)-1 {
				if _, nested := current[ident].(map[string]any); !nested {
					current[ident] = templateHeader(strings.ToUpper(strings.Join(chain, ".")))
				}
				break
			}
			next, ok := current[ident].(map[string]any)
			if !ok {
				next = make(map[string]any)
				current[ident] = next
			}
			current = next
		}
	}
	return data
}

func templateData(value any) any {
	switch v := value.(type) {
	case nil:
		return templateNull("")
	case map[string]any:
		out := make(map[string]any, len(v))
		for key, item := range v {
			out[key] = templateData(item)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = templateData(item)
		}
		return out
	default:
		return value
	}
}
