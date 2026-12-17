package scan

import (
	"os"
	"regexp"
	"testing"
	"testing/fstest"
)

// Every example in the skill must be accepted by the real reader.
func TestSkillExamplesParse(t *testing.T) {
	raw, err := os.ReadFile("../../skills/shiplet-config/SKILL.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := regexp.MustCompile("(?s)```json\n(.*?)```").FindAllSubmatch(raw, -1)
	if len(blocks) == 0 {
		t.Fatal("no examples found")
	}
	for i, b := range blocks {
		fsys := fstest.MapFS{"shiplet.json": {Data: b[1]}}
		if _, err := readConfig(fsys); err != nil {
			t.Errorf("example %d: %v", i+1, err)
		}
	}
}
