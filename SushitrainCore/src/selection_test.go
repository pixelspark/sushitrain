package sushitrain

import (
	"slices"
	"testing"
)

func TestRemoveNested(t *testing.T) {
	beforeAfter := [][][]string{
		[][]string{
			[]string{"!/a", "!/a/b", "*"}, []string{"!/a", "*"},
			[]string{"!/a", "!/a", "*"}, []string{"!/a", "*"},
			[]string{"!/a", "!/a", "!/a/b", "*"}, []string{"!/a", "*"},
			[]string{"(?d).DS_Store", "!/a", "!/a", "!/a/b", "*"}, []string{"!/a", "*"},
		},
	}

	for _, ba := range beforeAfter {
		sel := newSelection(ba[0])
		if !slices.Equal(sel.lines, ba[1]) {
			t.Errorf("mismatch: %s %s", sel.lines, ba[1])
		}
	}
}

func TestIsSelective(t *testing.T) {
	goodFiles := [][]string{
		[]string{"*"},
		[]string{"!/a", "*"},
		[]string{"!/a", "", "!/b", "*"},
		[]string{"(?d).DS_Store", "!/2016-02-13", "!/b", "*"},
		[]string{"(?d).DS_Store", "!/2016-02-13", "!/b", "!/b/c", "*"},
		[]string{"(?d).DS_Store", "!/2016-02-13", "!/b", "// some comment in between", "!/b/c", "*"},
	}

	for _, file := range goodFiles {
		if !newSelection(file).isSelectiveIgnore() {
			t.Errorf("file is not selective ignore: %s", file)
		}
	}

	badFiles := [][]string{
		[]string{""},
		[]string{"!a", "*"},
		[]string{"!/a", "*", "// last line cant be a comment"},
		[]string{"!/a", "", "b", "*"},
		[]string{"(?d).DS_Store", "!/2016-02-13", "(?d)*.txt", "!/b", "*"},
		[]string{"(?d).DS_Store", "!/2016-02-13", "(?d)**s/*.txt", "!/b", "*"},
	}

	for _, file := range badFiles {
		if newSelection(file).isSelectiveIgnore() {
			t.Errorf("file is selective ignore: %s", file)
		}
	}
}

func TestChanges(t *testing.T) {
	lines := []string{"(?d).DS_Store", "(?d)*.json", "(?d)*.json", "!/a/b", "*"}

	sel := newSelection(lines)
	if !sel.isSelectiveIgnore() {
		t.Errorf("file is not selective ignore but it should be")
	}

	// Remove invalid file selection and check if we are still selective
	sel.setExplicitlySelected(map[string]bool{
		"!/x/y/z": false,
	})

	if !sel.isSelectiveIgnore() {
		t.Errorf("file is not selective ignore after change 1 but it should be")
	}

	// Remove file selection and check if we are still selective
	sel.setExplicitlySelected(map[string]bool{
		"!/a/b": false,
	})

	if !sel.isSelectiveIgnore() {
		t.Errorf("file is not selective ignore after change 2 but it should be")
	}

	// Add a file selection and check if we are still selective
	sel.setExplicitlySelected(map[string]bool{
		"!/q/w/e/r": true,
	})

	if !sel.isSelectiveIgnore() {
		t.Errorf("file is not selective ignore after change 3 but it should be")
	}

	// Set global patterns and check if we are still selective
	err := sel.setGlobalIgnorePatterns([]string{"(?d)*.json", "(?d)*.txt", "(?d).DS_Store"})
	if err != nil {
		t.Errorf("SetGlobalIgnorePatterns failed: %e", err)
	}

	if !sel.isSelectiveIgnore() {
		t.Errorf("file is not selective ignore after change 4 but it should be")
	}
}

func TestNestedSelectionWithSharedPrefixIsKept(t *testing.T) {
	// "!/a/some" is not a parent of "!/a/something/x"
	lines := []string{"!/a/some", "!/a/something/x", "*"}
	sel := newSelection(lines)
	if !slices.Equal(sel.lines, lines) {
		t.Errorf("mismatch: %s %s", sel.lines, lines)
	}

	sel = newSelection([]string{"!/a/some", "*"})
	err := sel.setExplicitlySelected(map[string]bool{"a/something/x": true})
	if err != nil {
		t.Fatalf("selecting a path with a shared prefix failed: %s", err)
	}
	expected := []string{"!/a/some", "!/a/something/x", "*"}
	if !slices.Equal(sel.lines, expected) {
		t.Errorf("mismatch: %s %s", sel.lines, expected)
	}
}

func TestSelectingDirectoryReplacesSelectionsInside(t *testing.T) {
	sel := newSelection([]string{"(?d).DS_Store", "!/p/a/f1", "!/p/a/f2", "!/p/b", "!/pq", "!/q", "*"})
	err := sel.setExplicitlySelected(map[string]bool{"p": true})
	if err != nil {
		t.Fatalf("selecting a directory with selections inside failed: %s", err)
	}
	expected := []string{"(?d).DS_Store", "!/pq", "!/q", "!/p", "*"}
	if !slices.Equal(sel.lines, expected) {
		t.Errorf("mismatch after select: %s %s", sel.lines, expected)
	}

	// Deselecting the directory leaves no selections inside it behind
	err = sel.setExplicitlySelected(map[string]bool{"p": false})
	if err != nil {
		t.Fatalf("deselecting the directory failed: %s", err)
	}
	expected = []string{"(?d).DS_Store", "!/pq", "!/q", "*"}
	if !slices.Equal(sel.lines, expected) {
		t.Errorf("mismatch after deselect: %s %s", sel.lines, expected)
	}
}

func TestSelectingImplicitlySelectedPathChangesNothing(t *testing.T) {
	lines := []string{"!/p", "*"}
	sel := newSelection(lines)
	err := sel.setExplicitlySelected(map[string]bool{"p/a/f1": true})
	if err != nil {
		t.Fatalf("selecting an implicitly selected path failed: %s", err)
	}
	if !slices.Equal(sel.lines, lines) {
		t.Errorf("mismatch: %s %s", sel.lines, lines)
	}
}

func TestSelectingDirectoryAndItsChildrenTogether(t *testing.T) {
	// Map iteration order is random, so repeat to catch order-dependent results
	for range 50 {
		sel := newSelection([]string{"!/p/a/f1", "*"})
		err := sel.setExplicitlySelected(map[string]bool{"p/a/f2": true, "p": true, "p/b": true})
		if err != nil {
			t.Fatalf("selecting a directory together with its children failed: %s", err)
		}
		expected := []string{"!/p", "*"}
		if !slices.Equal(sel.lines, expected) {
			t.Fatalf("mismatch: %s %s", sel.lines, expected)
		}
	}
}
