package pathutil

import "testing"

func TestValidateRelativeAllowsSafePaths(t *testing.T) {
	valid := []string{
		"a.txt",
		"dir/a.txt",
		"dir/sub/file.bin",
		"中文/文件.txt",
		"a b/c.txt",
		"CONSOLE.txt",
		"LPT10.txt",
	}
	for _, p := range valid {
		if err := ValidateRelative(p); err != nil {
			t.Errorf("ValidateRelative(%q) error: %v", p, err)
		}
	}
}

func TestValidateRelativeRejectsTraversalAndSpecialPaths(t *testing.T) {
	invalid := []string{
		"",
		"../a",
		"a/../../b",
		"a/..",
		"a/./b",
		"/etc/passwd",
		`\windows\system32`,
		`C:\temp\a`,
		"C:/temp/a",
		"C:a",
		`a\b`,
		"a.txt:ads",
		"dir/a.txt:stream",
		"a\x00b",
		"a\x1fb",
		"dir/",
		"a//b",
		"..",
		".",
	}
	for _, p := range invalid {
		if err := ValidateRelative(p); err == nil {
			t.Errorf("ValidateRelative(%q) succeeded, want error", p)
		}
	}
}

func TestValidateRelativeRejectsWindowsNames(t *testing.T) {
	invalid := []string{
		"CON", "con", "CON.txt", "dir/aux", "NUL.tar.gz",
		"COM1", "com9.txt", "LPT1.log", "CONOUT$",
		"trailing.", "trailing ", "dir/name.", "dir/name ",
		"CON .txt",
	}
	for _, p := range invalid {
		if err := ValidateRelative(p); err == nil {
			t.Errorf("ValidateRelative(%q) succeeded, want error", p)
		}
	}

	valid := []string{"CONS", "COM10", "LPT0", "console.log", "a.CON"}
	for _, p := range valid {
		if err := ValidateRelative(p); err != nil {
			t.Errorf("ValidateRelative(%q) error: %v", p, err)
		}
	}
}
