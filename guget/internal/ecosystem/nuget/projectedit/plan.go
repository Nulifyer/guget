package projectedit

import (
	"encoding/xml"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/nulifyer/guget/internal/edit"
)

type Kind int

const (
	AddReference Kind = iota
	AddVersion
	RemoveReference
	RemoveGlobalReference
)

type Operation struct {
	Kind    Kind
	Path    string
	Package string
	Version string
}

// BuildPlan prepares the whole operation before any writes. Identical edits to
// a shared props file are planned once; conflicting edits are refused.
func BuildPlan(operations ...Operation) (edit.Plan, error) {
	return BuildPlanOn(nil, operations...)
}

// BuildPlanOn is BuildPlan on top of edits not written yet: each file is
// edited as pending leaves it, and its change's Before is the file on disk.
func BuildPlanOn(pending []edit.Change, operations ...Operation) (edit.Plan, error) {
	seen := make(map[string]Operation)
	var changes []edit.Change
	for _, op := range operations {
		path, err := filepath.Abs(op.Path)
		if err != nil {
			return edit.Plan{}, err
		}
		op.Path = path
		if previous, ok := seen[path]; ok {
			if previous.Kind == op.Kind && strings.EqualFold(previous.Package, op.Package) && previous.Version == op.Version {
				continue
			}
			return edit.Plan{}, fmt.Errorf("conflicting package edits to %s", path)
		}
		seen[path] = op
		var change edit.Change
		switch op.Kind {
		case AddReference:
			change, err = planAddXMLElement(pending, path, "PackageReference", op.Package, op.Version)
		case AddVersion:
			change, err = planAddXMLElement(pending, path, "PackageVersion", op.Package, op.Version)
		case RemoveReference:
			change, err = planRemoveElement(pending, path, op.Package, "PackageReference")
		case RemoveGlobalReference:
			change, err = planRemoveElement(pending, path, op.Package, globalTag)
		default:
			err = fmt.Errorf("unknown package edit kind %d", op.Kind)
		}
		if err != nil {
			return edit.Plan{}, err
		}
		changes = append(changes, change)
	}
	return edit.NewPlan(changes...)
}

// IncludesReference reports whether path has a PackageReference Include for
// packageID. An Update changes an earlier item and declares nothing.
func IncludesReference(path, packageID string) (bool, error) {
	return IncludesReferenceOn(nil, path, packageID)
}

// IncludesReferenceOn is IncludesReference of the file as pending leaves it.
func IncludesReferenceOn(pending []edit.Change, path, packageID string) (bool, error) {
	data, err := edit.ReadAfter(pending, path)
	if err != nil {
		return false, err
	}
	elements, err := scanPackageElements(data)
	if err != nil {
		return false, err
	}
	for _, element := range elements {
		if element.include && strings.EqualFold(element.tag, "PackageReference") && strings.EqualFold(element.name, packageID) {
			return true, nil
		}
	}
	return false, nil
}

func DefinesPackage(path, packageID string) (bool, error) {
	return DefinesPackageOn(nil, path, packageID)
}

// DefinesPackageOn is DefinesPackage of the file as pending leaves it.
func DefinesPackageOn(pending []edit.Change, path, packageID string) (bool, error) {
	return hasPackageElement(pending, path, packageID, "")
}

func hasPackageElement(pending []edit.Change, path, packageID, tag string) (bool, error) {
	data, err := edit.ReadAfter(pending, path)
	if err != nil {
		return false, err
	}
	elements, err := scanPackageElements(data)
	if err != nil {
		return false, err
	}
	for _, element := range elements {
		if strings.EqualFold(element.name, packageID) && (tag == "" || strings.EqualFold(element.tag, tag)) {
			return true, nil
		}
	}
	return false, nil
}

// LiteralVersion returns the single unconditional source expression used by
// planning. Conditional, duplicate, or property-backed definitions are read-only.
func LiteralVersion(path, packageID string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	elements, err := scanPackageElements(data)
	if err != nil {
		return "", err
	}
	var matches []packageElement
	for _, element := range elements {
		if strings.EqualFold(element.name, packageID) {
			matches = append(matches, element)
		}
	}
	if len(matches) != 1 {
		return "", fmt.Errorf("package %q in %s has %d definitions; ownership is not unique", packageID, path, len(matches))
	}
	element := matches[0]
	if element.conditional {
		return "", fmt.Errorf("package %q in %s has conditional ownership and is read-only", packageID, path)
	}
	expression := packageElementVersionExpression(data[element.start:element.end], element.tag)
	if strings.Contains(expression, "$(") {
		return "", fmt.Errorf("package %q in %s uses property expression %q and is read-only", packageID, path, expression)
	}
	return expression, nil
}

func packageElementVersionExpression(raw []byte, tag string) string {
	var element struct {
		VersionAttr         string `xml:"Version,attr"`
		VersionOverrideAttr string `xml:"VersionOverride,attr"`
		VersionChild        string `xml:"Version"`
		OverrideChild       string `xml:"VersionOverride"`
	}
	if xml.Unmarshal(raw, &element) != nil {
		return ""
	}
	if strings.EqualFold(tag, "PackageReference") {
		for _, value := range []string{element.VersionOverrideAttr, element.OverrideChild, element.VersionAttr, element.VersionChild} {
			if value != "" {
				return value
			}
		}
		return ""
	}
	if element.VersionAttr != "" {
		return element.VersionAttr
	}
	return element.VersionChild
}
