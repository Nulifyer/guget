package pypi

import (
	"encoding/json"
	"html"
	"strings"
)

// parseSimpleHTML reads a PEP 503 project page: one anchor per file, with
// PEP 592 data-yanked, PEP 658/714 data-core-metadata (or the older
// data-dist-info-metadata), PEP 792's pypi:project-status meta tags, and
// the data-upload-time that uv and download.pytorch.org know.
// It reads the anchors' attributes without building a document tree, as
// pip's own parser does.
func parseSimpleHTML(body []byte) simpleDoc {
	var doc simpleDoc
	s := string(body)
	lower := strings.ToLower(s)
	var status, reason string
	for i := 0; ; {
		open := strings.IndexByte(lower[i:], '<')
		if open < 0 {
			break
		}
		open += i
		tag, attrs, end := readTag(s, open)
		i = end
		switch tag {
		case "a":
			href, ok := attrs["href"]
			if !ok {
				continue
			}
			text := ""
			if close := strings.Index(lower[end:], "</a"); close >= 0 {
				text = strings.TrimSpace(html.UnescapeString(s[end : end+close]))
			}
			f := simpleFile{Filename: text, URL: href, RequiresPython: attrs["data-requires-python"], UploadTime: attrs["data-upload-time"]}
			if _, frag, ok := strings.Cut(href, "#"); ok {
				if algo, digest, ok := strings.Cut(frag, "="); ok && algo != "" && digest != "" {
					f.Hashes = map[string]string{strings.ToLower(algo): digest}
				}
			}
			if f.Filename == "" {
				f.Filename = fileNameOf(href)
			}
			if y, ok := attrs["data-yanked"]; ok {
				f.Yanked, _ = json.Marshal(y)
				if y == "" {
					f.Yanked = json.RawMessage("true")
				}
			}
			for _, name := range []string{"data-core-metadata", "data-dist-info-metadata"} {
				if v, ok := attrs[name]; ok && v != "false" {
					f.CoreMetadata = json.RawMessage("true")
				}
			}
			doc.Files = append(doc.Files, f)
		case "meta":
			switch attrs["name"] {
			case "pypi:project-status":
				status = attrs["content"]
			case "pypi:project-status-reason":
				reason = attrs["content"]
			}
		}
	}
	if status != "" {
		doc.ProjectStatus = &struct {
			Status string `json:"status"`
			Reason string `json:"reason"`
		}{status, reason}
	}
	return doc
}

// fileNameOf is the last path segment of a file URL.
func fileNameOf(href string) string {
	href, _, _ = strings.Cut(href, "#")
	href, _, _ = strings.Cut(href, "?")
	return href[strings.LastIndexByte(href, '/')+1:]
}

// readTag reads the tag that opens at s[start] ('<'): its lower-case name,
// its attributes with entities decoded, and the offset after its '>'.
// Comments, closing tags, and declarations give an empty name.
func readTag(s string, start int) (string, map[string]string, int) {
	i := start + 1
	if strings.HasPrefix(s[i:], "!--") {
		if end := strings.Index(s[i:], "-->"); end >= 0 {
			return "", nil, i + end + 3
		}
		return "", nil, len(s)
	}
	nameStart := i
	for i < len(s) && !isTagSpace(s[i]) && s[i] != '>' && s[i] != '/' {
		i++
	}
	name := strings.ToLower(s[nameStart:i])
	if name == "" || !isAlnum(name[0]) {
		end := strings.IndexByte(s[i:], '>')
		if end < 0 {
			return "", nil, len(s)
		}
		return "", nil, i + end + 1
	}
	attrs := map[string]string{}
	for i < len(s) {
		for i < len(s) && (isTagSpace(s[i]) || s[i] == '/') {
			i++
		}
		if i >= len(s) {
			break
		}
		if s[i] == '>' {
			return name, attrs, i + 1
		}
		keyStart := i
		for i < len(s) && !isTagSpace(s[i]) && s[i] != '=' && s[i] != '>' && s[i] != '/' {
			i++
		}
		key := strings.ToLower(s[keyStart:i])
		for i < len(s) && isTagSpace(s[i]) {
			i++
		}
		value := ""
		if i < len(s) && s[i] == '=' {
			i++
			for i < len(s) && isTagSpace(s[i]) {
				i++
			}
			if i < len(s) && (s[i] == '"' || s[i] == '\'') {
				quote := s[i]
				end := strings.IndexByte(s[i+1:], quote)
				if end < 0 {
					end = len(s) - i - 1
				}
				value = s[i+1 : i+1+end]
				i += end + 2
			} else {
				valueStart := i
				for i < len(s) && !isTagSpace(s[i]) && s[i] != '>' {
					i++
				}
				value = s[valueStart:i]
			}
		}
		if _, seen := attrs[key]; !seen && key != "" {
			attrs[key] = html.UnescapeString(value)
		}
	}
	return name, attrs, len(s)
}

func isTagSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }
