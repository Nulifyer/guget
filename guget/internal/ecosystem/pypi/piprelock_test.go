package pypi

import "testing"

func TestWheelRuns(t *testing.T) {
	py, _ := ParseVersion("3.12")
	for name, want := range map[string]truth{
		"a-1.0-py3-none-any.whl":                                        yes,
		"a-1.0-py2.py3-none-any.whl":                                    yes,
		"a-1.0-py2-none-any.whl":                                        no,
		"a-1.0-py311-none-any.whl":                                      yes,
		"a-1.0-py313-none-any.whl":                                      no,
		"a-1.0-1-cp312-cp312-manylinux_2_17_x86_64.whl":                 maybe,
		"a-1.0-cp313-cp313-manylinux_2_17_x86_64.whl":                   no,
		"a-1.0-cp38-abi3-manylinux_2_17_x86_64.whl":                     maybe,
		"a-1.0-cp38-cp38-manylinux_2_17_x86_64.whl":                     no,
		"a-1.0-cp313-abi3-win_amd64.whl":                                no,
		"a-1.0-pp310-pypy310_pp73-win_amd64.whl":                        no,
		"a-1.0-cp312-cp312t-win_amd64.whl":                              no,
		"a-1.0-py3-none-manylinux_2_17_x86_64.manylinux2014_x86_64.whl": maybe,
		"a-1.0.whl": maybe,
	} {
		if got := wheelRuns(name, py); got != want {
			t.Errorf("%s: %v, want %v", name, got, want)
		}
	}
}

func TestPipPythonHolds(t *testing.T) {
	py, _ := ParseVersion("3.12")
	for spec, want := range map[string]truth{
		"": yes, ">=3.8": yes, ">=3.12": yes, ">=3.12.2": maybe, "<3.12": no, "<3.13": yes, "!=3.12.3": maybe, ">=3.13": no, "~=3.6": yes, "garbage": maybe,
	} {
		if got := pipPythonHolds(spec, py); got != want {
			t.Errorf("%q: %v, want %v", spec, got, want)
		}
	}
}

func TestMarkerText(t *testing.T) {
	for in, want := range map[string]string{
		"python_version<'3.8'":    `python_version < "3.8"`,
		"'3.8' > python_version":  `"3.8" > python_version`,
		"(sys_platform=='win32')": `sys_platform == "win32"`,
		"(a == 'x')":              "",
		"os_name=='a' or os_name=='b' and python_version  not in '3.8'":                           `os_name == "a" or os_name == "b" and python_version not in "3.8"`,
		"(os_name=='a' or os_name=='b') and (python_version>'3')":                                 `(os_name == "a" or os_name == "b") and python_version > "3"`,
		"((os_name=='a' or os_name=='b') and (python_version>'3'))":                               `(os_name == "a" or os_name == "b") and python_version > "3"`,
		"(os_name=='a') or (os_name=='b')":                                                        `os_name == "a" or os_name == "b"`,
		"(os_name=='a' and sys_platform=='b') or (os_name=='b' and platform_machine != 'x86_64')": `(os_name == "a" and sys_platform == "b") or (os_name == "b" and platform_machine != "x86_64")`,
	} {
		if got, ok := markerText(in); got != want || ok != (want != "") {
			t.Errorf("%s: %q %v, want %q", in, got, ok, want)
		}
	}
}

func TestExtraOnly(t *testing.T) {
	for line, want := range map[string]bool{
		`a; extra == "x"`:                          true,
		`a; extra == "x" and python_version < "3"`: true,
		`a; (extra == "x") or extra == "y"`:        true,
		`a; extra == "x" or python_version < "3"`:  false,
		`a; python_version < "3"`:                  false,
		`a; extra != "x"`:                          false,
		"a":                                        false,
	} {
		if got := extraOnly(line); got != want {
			t.Errorf("%s: %v", line, got)
		}
	}
}
