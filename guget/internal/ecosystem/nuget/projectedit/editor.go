// Package projectedit plans source-preserving NuGet XML edits independently of the UI.
package projectedit

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"

	"github.com/nulifyer/guget/internal/ecosystem"
	editplan "github.com/nulifyer/guget/internal/edit"
)

func isExactLock(s string) bool {
	return len(s) > 2 && s[0] == '[' && s[len(s)-1] == ']' && !strings.ContainsRune(s, ',')
}

type packageElement struct {
	conditional bool
	condition   string // the conditions on it and around it, joined
	include     bool   // Include item rather than Update
	tag         string
	name        string
	start       int
	startTagEnd int
	end         int
}

// scanPackageElements uses the XML tokenizer to find exact element byte ranges.
// The editor can then preserve comments and formatting outside the target node.
func scanPackageElements(data []byte) ([]packageElement, error) {
	if _, _, err := insertionPoints(data, "", ""); err != nil {
		return nil, err
	}
	decoder := xml.NewDecoder(bytes.NewReader(data))
	var active []packageElement
	var found []packageElement
	var conditions []string
	for {
		before := int(decoder.InputOffset())
		tok, err := decoder.Token()
		after := int(decoder.InputOffset())
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("parse project XML: %w", err)
		}
		switch token := tok.(type) {
		case xml.StartElement:
			condition := ""
			if len(conditions) > 0 {
				condition = conditions[len(conditions)-1]
			}
			for _, attr := range token.Attr {
				if strings.EqualFold(attr.Name.Local, "Condition") && strings.TrimSpace(attr.Value) != "" {
					if condition != "" {
						condition += " And "
					}
					condition += attr.Value
				}
			}
			conditions = append(conditions, condition)
			if condition != "" && len(active) > 0 {
				active[len(active)-1].conditional = true
			}
			if !strings.EqualFold(token.Name.Local, "PackageReference") &&
				!strings.EqualFold(token.Name.Local, "PackageVersion") &&
				!strings.EqualFold(token.Name.Local, globalTag) {
				continue
			}
			name := ""
			include := false
			for _, attr := range token.Attr {
				if strings.EqualFold(attr.Name.Local, "Include") || strings.EqualFold(attr.Name.Local, "Update") {
					name = attr.Value
					include = strings.EqualFold(attr.Name.Local, "Include")
					break
				}
			}
			active = append(active, packageElement{
				tag: token.Name.Local, name: name, include: include, start: before, startTagEnd: after, conditional: condition != "", condition: condition,
			})
		case xml.EndElement:
			conditions = conditions[:len(conditions)-1]
			if len(active) == 0 || !strings.EqualFold(active[len(active)-1].tag, token.Name.Local) {
				continue
			}
			element := active[len(active)-1]
			active = active[:len(active)-1]
			element.end = after
			found = append(found, element)
		}
	}
	return found, nil
}

func attrPattern(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)(\b` + regexp.QuoteMeta(name) + `\s*=\s*["'])[^"']*(["'])`)
}

func childPattern(name string) *regexp.Regexp {
	return regexp.MustCompile(`(?is)(<\s*` + regexp.QuoteMeta(name) + `\b[^>]*>)[^<]*(</\s*` + regexp.QuoteMeta(name) + `\s*>)`)
}

func replaceElementVersion(raw []byte, tag, version string) ([]byte, bool) {
	startEnd := bytes.IndexByte(raw, '>')
	if startEnd < 0 {
		return raw, false
	}
	startTag := raw[:startEnd+1]
	fields := []string{"Version"}
	if strings.EqualFold(tag, "PackageReference") {
		fields = []string{"VersionOverride", "Version"}
	}
	for _, field := range fields {
		re := attrPattern(field)
		if re.Match(startTag) {
			updated := replaceVersionMatch(re, startTag, version)
			return append(append([]byte(nil), updated...), raw[startEnd+1:]...), true
		}
		re = childPattern(field)
		if re.Match(raw) {
			return replaceVersionMatch(re, raw, version), true
		}
	}
	return raw, false
}

// replaceVersionMatch inserts version as literal text. regexp replacement
// strings interpret '$' specially, but MSBuild version expressions may
// legitimately contain property syntax such as $(VersionProperty).
func replaceVersionMatch(re *regexp.Regexp, input []byte, version string) []byte {
	match := re.FindSubmatchIndex(input)
	if len(match) < 6 {
		return input
	}
	result := make([]byte, 0, len(input)+len(version))
	result = append(result, input[:match[0]]...)
	result = append(result, input[match[2]:match[3]]...)
	result = append(result, version...)
	result = append(result, input[match[4]:match[5]]...)
	result = append(result, input[match[1]:]...)
	return result
}

func removeElementBytes(data []byte, element packageElement) []byte {
	lineStart := bytes.LastIndexByte(data[:element.start], '\n') + 1
	lineEnd := len(data)
	if rel := bytes.IndexByte(data[element.end:], '\n'); rel >= 0 {
		lineEnd = element.end + rel + 1
	}
	if len(bytes.TrimSpace(data[lineStart:element.start])) == 0 &&
		len(bytes.TrimSpace(data[element.end:lineEnd])) == 0 {
		return append(append([]byte(nil), data[:lineStart]...), data[lineEnd:]...)
	}
	return append(append([]byte(nil), data[:element.start]...), data[element.end:]...)
}

// RemovePackageReference removes the exact PackageReference element for pkgName.
// PackageVersion elements are left alone because a central version can be shared.
func RemovePackageReference(filePath, pkgName string) error {
	change, err := PlanRemovePackageReference(filePath, pkgName)
	if err != nil {
		return err
	}
	plan, err := editplan.NewPlan(change)
	if err != nil {
		return err
	}
	_, err = plan.ApplyContext(context.Background())
	return err
}

func PlanRemovePackageReference(filePath, pkgName string) (editplan.Change, error) {
	return planRemoveElement(nil, filePath, pkgName, "PackageReference")
}

// globalTag is a reference every project importing its file has.
const globalTag = "GlobalPackageReference"

func planRemoveElement(pending []editplan.Change, filePath, pkgName, tag string) (editplan.Change, error) {
	before, data, err := readBoth(pending, filePath)
	if err != nil {
		return editplan.Change{}, err
	}

	elements, err := scanPackageElements(data)
	if err != nil {
		return editplan.Change{}, fmt.Errorf("scan %s: %w", filePath, err)
	}
	matches := 0
	for _, element := range elements {
		if strings.EqualFold(element.tag, tag) && strings.EqualFold(element.name, pkgName) {
			if element.conditional {
				return editplan.Change{}, fmt.Errorf("package %q in %s has conditional ownership and is read-only", pkgName, filePath)
			}
			matches++
		}
	}
	if matches > 1 {
		return editplan.Change{}, fmt.Errorf("package %q has %d %s nodes in %s; conditional or duplicate ownership is read-only", pkgName, matches, tag, filePath)
	}
	after := data
	for i := len(elements) - 1; i >= 0; i-- {
		element := elements[i]
		if strings.EqualFold(element.tag, tag) && strings.EqualFold(element.name, pkgName) {
			after = removeElementBytes(data, element)
			break
		}
	}
	return newProjectChange(filePath, before, after)
}

// readBoth is the file at path on disk and as pending leaves it.
func readBoth(pending []editplan.Change, path string) (before, data []byte, err error) {
	if before, err = editplan.ReadBefore(pending, path); err == nil {
		data, err = editplan.ReadAfter(pending, path)
	}
	if err != nil {
		return nil, nil, fmt.Errorf("read %s: %w", path, err)
	}
	return before, data, nil
}

// AddPackageReference inserts a new <PackageReference> element into a project or props file.
// If version is empty, the element is written without a Version attribute (for CPM projects).
func AddPackageReference(filePath, pkgName, version string) error {
	return addXMLElement(filePath, "PackageReference", pkgName, version)
}

// FrameworkReference is a PackageReference only some target frameworks
// read, by their TargetFramework values.
type FrameworkReference struct {
	Frameworks []string
	Version    string
}

// condition is the MSBuild condition that holds for r's frameworks.
func (r FrameworkReference) condition() string {
	parts := make([]string, 0, len(r.Frameworks))
	for _, framework := range r.Frameworks {
		parts = append(parts, "'$(TargetFramework)' == '"+framework+"'")
	}
	return strings.Join(parts, " Or ")
}

// PlanAddFrameworkReferences adds a PackageReference of pkgName for each of
// references, in an ItemGroup with that one's framework condition: the one
// the file has, or a new one. The file on disk must not reference pkgName
// yet. It is edited as pending leaves it: a framework pending already gives
// the same version is left out, and another version is refused.
func PlanAddFrameworkReferences(pending []editplan.Change, filePath, pkgName string, references []FrameworkReference) (editplan.Change, error) {
	before, data, err := readBoth(pending, filePath)
	if err != nil {
		return editplan.Change{}, err
	}
	onDisk, err := referencesOf(before, pkgName)
	if err != nil {
		return editplan.Change{}, err
	}
	if len(onDisk) > 0 {
		return editplan.Change{}, fmt.Errorf("%s already references %s", filePath, pkgName)
	}
	added, err := referencesOf(data, pkgName)
	if err != nil {
		return editplan.Change{}, err
	}
	after := data
	for _, reference := range references {
		if err := ValidateVersion(reference.Version); err != nil {
			return editplan.Change{}, err
		}
		if len(reference.Frameworks) == 0 {
			return editplan.Change{}, fmt.Errorf("no target framework given for %s %s", pkgName, reference.Version)
		}
		var left []string
		for _, framework := range reference.Frameworks {
			at := slices.IndexFunc(added, func(e packageElement) bool { return e.appliesTo(framework) })
			if at < 0 {
				left = append(left, framework)
				continue
			}
			have := packageElementVersionExpression(data[added[at].start:added[at].end], added[at].tag)
			if err := ecosystem.PendingAdded(filePath, pkgName+" for "+framework, have, reference.Version); err != nil {
				return editplan.Change{}, err
			}
		}
		if len(left) == 0 {
			continue
		}
		reference.Frameworks = left
		if after, err = addXMLElementData(after, filePath, "PackageReference", pkgName, reference.Version, reference.condition()); err != nil {
			return editplan.Change{}, err
		}
	}
	return newProjectChange(filePath, before, after)
}

// referencesOf are the PackageReferences of pkgName in the project file data.
func referencesOf(data []byte, pkgName string) ([]packageElement, error) {
	elements, err := scanPackageElements(data)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(elements, func(e packageElement) bool {
		return !strings.EqualFold(e.tag, "PackageReference") || !strings.EqualFold(e.name, pkgName)
	}), nil
}

// appliesTo reports whether e, a reference guget wrote, holds for framework:
// it has no condition, or one that names it (FrameworkReference.condition).
func (e packageElement) appliesTo(framework string) bool {
	squeeze := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), "")) }
	one := FrameworkReference{Frameworks: []string{framework}}
	return e.condition == "" || strings.Contains(squeeze(e.condition), squeeze(one.condition()))
}

// ConditionalReferenceOn reports whether the project file at path, as
// pending leaves it, references pkgName under a condition.
func ConditionalReferenceOn(pending []editplan.Change, path, pkgName string) (bool, error) {
	data, err := editplan.ReadAfter(pending, path)
	if err != nil {
		return false, err
	}
	references, err := referencesOf(data, pkgName)
	return slices.ContainsFunc(references, func(e packageElement) bool { return e.conditional }), err
}

// AddPackageVersion inserts a new <PackageVersion> element into a Directory.Packages.props file.
func AddPackageVersion(filePath, pkgName, version string) error {
	return addXMLElement(filePath, "PackageVersion", pkgName, version)
}

// addXMLElement inserts a new XML element (PackageReference or PackageVersion) into a
// project or props file without altering any other formatting.
func addXMLElement(filePath, elementTag, pkgName, version string) error {
	change, err := planAddXMLElement(nil, filePath, elementTag, pkgName, version)
	if err != nil {
		return err
	}
	plan, err := editplan.NewPlan(change)
	if err != nil {
		return err
	}
	_, err = plan.ApplyContext(context.Background())
	return err
}

func planAddXMLElement(pending []editplan.Change, filePath, elementTag, pkgName, version string) (editplan.Change, error) {
	if version != "" {
		if err := ValidateVersion(version); err != nil {
			return editplan.Change{}, err
		}
	}
	if strings.Contains(version, "$(") {
		return editplan.Change{}, fmt.Errorf("MSBuild property expressions are read-only edit targets: %q", version)
	}
	before, data, err := readBoth(pending, filePath)
	if err != nil {
		return editplan.Change{}, err
	}
	after, err := addXMLElementData(data, filePath, elementTag, pkgName, version, "")
	if err != nil {
		return editplan.Change{}, err
	}
	return newProjectChange(filePath, before, after)
}

func newProjectChange(filePath string, before, after []byte) (editplan.Change, error) {
	if _, _, err := insertionPoints(after, "", ""); err != nil {
		return editplan.Change{}, fmt.Errorf("validate resulting %s: %w", filePath, err)
	}
	return editplan.NewChange(filePath, before, after)
}
