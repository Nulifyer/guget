package msbuild

import (
	"bytes"
	"encoding/xml"
	"path/filepath"
	"regexp"
	"strings"
)

// solutionProjectLine is a project's line in a .sln file:
// Project("{type}") = "Name", "dir\Name.csproj", "{id}".
var solutionProjectLine = regexp.MustCompile(`(?m)^\s*Project\("[^"]*"\)\s*=\s*"[^"]*"\s*,\s*"([^"]*)"`)

// SolutionProjects are the paths a .sln or .slnx file at path, with the text
// data, lists: from its folder, with slashes. A .slnf only filters a solution,
// so it lists none.
func SolutionProjects(path string, data []byte) []string {
	var listed []string
	switch strings.ToLower(filepath.Ext(path)) {
	case ".sln":
		for _, match := range solutionProjectLine.FindAllSubmatch(data, -1) {
			listed = append(listed, string(match[1]))
		}
	case ".slnx":
		decoder := xml.NewDecoder(bytes.NewReader(data))
		for {
			token, err := decoder.Token()
			if err != nil {
				break
			}
			element, ok := token.(xml.StartElement)
			if !ok || element.Name.Local != "Project" {
				continue
			}
			for _, attr := range element.Attr {
				if attr.Name.Local == "Path" {
					listed = append(listed, attr.Value)
				}
			}
		}
	}
	for i, project := range listed {
		listed[i] = strings.ReplaceAll(strings.TrimSpace(project), `\`, "/")
	}
	return listed
}
