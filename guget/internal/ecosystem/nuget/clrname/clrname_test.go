package clrname_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nulifyer/guget/internal/ecosystem/nuget/clrname"
	"github.com/nulifyer/guget/internal/ecosystem/nuget/clrname/clrnametest"
)

// The names are those nuget.exe wrote for these assemblies, but for the
// satellite's, which it does not reference.
var compiled = []struct {
	file, want string
	anyCPU     bool
}{
	{"Lib.A.assembly", "Lib.A, Version=2.0.0.0, Culture=neutral, PublicKeyToken=d58239f17a2fe280", true},
	{"Lib.C.assembly", "Lib.C, Version=2.1.0.0, Culture=neutral, PublicKeyToken=null", true},
	{"Lib.X86.assembly", "Lib.X86, Version=1.2.3.4, Culture=neutral, PublicKeyToken=ed3c389a6b36aaae", false},
	{"Lib.A.resources.assembly", "Lib.A.resources, Version=2.0.0.0, Culture=de, PublicKeyToken=d58239f17a2fe280", true},
}

func TestReadCompiled(t *testing.T) {
	for _, tt := range compiled {
		data, err := os.ReadFile(filepath.Join("testdata", tt.file))
		if err != nil {
			t.Fatal(err)
		}
		got, err := clrname.Read(data)
		if err != nil || got.String() != tt.want || got.AnyCPU != tt.anyCPU {
			t.Errorf("%s: got %q, any CPU %v, %v; want %q, any CPU %v", tt.file, got, got.AnyCPU, err, tt.want, tt.anyCPU)
		}
	}
}

func TestReadDamaged(t *testing.T) {
	data, err := os.ReadFile("testdata/Lib.A.assembly")
	if err != nil {
		t.Fatal(err)
	}
	want, err := clrname.Read(data)
	if err != nil {
		t.Fatal(err)
	}
	for size := range data {
		if got, err := clrname.Read(data[:size]); err == nil && got.String() != want.String() {
			t.Fatalf("the first %d bytes read as %q", size, got)
		}
	}
	for at := range data { // no change may panic
		changed := bytes.Clone(data)
		changed[at] ^= 0xff
		_, _ = clrname.Read(changed)
	}
}

func TestReadNotAssembly(t *testing.T) {
	native := clrnametest.Assembly(clrname.Name{Name: "native"})
	clear(native[0x80+24+96+14*8:][:8]) // the CLI header's directory entry
	for name, data := range map[string][]byte{"empty": nil, "text": []byte("MZ no"), "native": native} {
		if got, err := clrname.Read(data); !errors.Is(err, clrname.ErrNotAssembly) {
			t.Errorf("%s: got %q, %v", name, got, err)
		}
	}
}

func TestReadBuilt(t *testing.T) {
	key := bytes.Repeat([]byte{7}, 160)
	for _, n := range []clrname.Name{
		{Name: "A.B", Version: [4]uint16{1, 2, 3, 65535}, PublicKey: key, AnyCPU: true},
		{Name: "Ä", Culture: "de-AT", Retargetable: true, PublicKey: key[:16]},
		{Name: "plain", AnyCPU: true},
	} {
		got, err := clrname.Read(clrnametest.Assembly(n))
		if err != nil || got.String() != n.String() || got.AnyCPU != n.AnyCPU || !bytes.Equal(got.PublicKey, n.PublicKey) {
			t.Errorf("got %+v, %v; want %+v", got, err, n)
		}
	}
}

// What an assembly refers to: of one the compiler made, and of one with all
// that the reader follows. Damaged references leave the name.
func TestReadReferences(t *testing.T) {
	data, err := os.ReadFile("testdata/Lib.X86.assembly")
	if err != nil {
		t.Fatal(err)
	}
	mscorlib := clrname.Reference{Name: "mscorlib", Version: "4.0.0.0", Token: "b77a5c561934e089"}
	if _, got, err := clrname.ReadReferences(data); err != nil || !slices.Contains(got, mscorlib) {
		t.Errorf("got %+v, %v", got, err)
	}
	n := clrname.Name{Name: "A", Version: [4]uint16{1}, PublicKey: bytes.Repeat([]byte{7}, 160)}
	want := []clrname.Reference{mscorlib, {Name: "B", Version: "1.2.3.4"}}
	built := clrnametest.Assembly(n, want...)
	if _, got, err := clrname.ReadReferences(built); err != nil || !slices.Equal(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
	at := bytes.Index(built, append([]byte{4, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}, binary.LittleEndian.AppendUint16(nil, 163)...))
	if at < 0 {
		t.Fatal("no row of mscorlib")
	}
	binary.LittleEndian.PutUint16(built[at+12:], 0xffff) // its token
	if name, got, err := clrname.ReadReferences(built); err == nil || got != nil || name.Name != "A" {
		t.Errorf("damaged: %+v, %+v, %v", name, got, err)
	}
	if name, err := clrname.Read(built); err != nil || name.Name != "A" {
		t.Errorf("damaged: %+v, %v", name, err)
	}
}
