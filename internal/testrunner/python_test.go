package testrunner

import (
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"testing"
)

func TestDetectRunsPytestWithThePythonThatIsInstalled(t *testing.T) {
	for _, test := range []struct {
		name      string
		installed []string
		want      string
	}{
		{name: "only python3", installed: []string{"python3"}, want: "python3"},
		{name: "only python", installed: []string{"python"}, want: "python"},
		{name: "both", installed: []string{"python", "python3"}, want: "python"},
		{name: "none", want: "python"},
	} {
		t.Run(test.name, func(t *testing.T) {
			bin := t.TempDir()
			for _, name := range test.installed {
				if runtime.GOOS == "windows" {
					name += ".exe"
				}
				if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\n"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", bin)
			root := t.TempDir()
			writeFile(t, filepath.Join(root, "pytest.ini"), "[pytest]\n")

			checks, err := Detect(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(checks) != 1 {
				t.Fatalf("checks = %+v, want only pytest", checks)
			}
			if want := []string{test.want, "-m", "pytest"}; !reflect.DeepEqual(checks[0].Command, want) {
				t.Fatalf("command = %v, want %v", checks[0].Command, want)
			}
		})
	}
}
