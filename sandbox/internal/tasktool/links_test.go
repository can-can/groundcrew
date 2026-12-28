package tasktool

import (
	"slices"
	"testing"
)

func TestReplaceLinks(t *testing.T) {
	mark := func(s string) string { return "{" + s + "}" }
	for in, want := range map[string]string{
		"no link":                              "no link",
		"![shot](./a.png) and [b](c.txt)":      "![shot]({./a.png}) and [b]({c.txt})",
		`[a](<my file.png> "title") x`:         `[a](<{my file.png}> "title") x`,
		`[a](x_(1).png "title")`:               `[a]({x_(1).png} "title")`,
		"`![shot](./a.png)` ![s](b.png)":       "`![shot](./a.png)` ![s]({b.png})",
		"``a ` ![x](y)`` [z](w)":               "``a ` ![x](y)`` [z]({w})",
		"one ` only [z](w)":                    "one ` only [z]({w})",
		`\[a](b)`:                              `\[a]({b})`,
		"```\n[a](b)\n```\n[c](d)\n":           "```\n[a](b)\n```\n[c]({d})\n",
		"~~~md\n```\n[a](b)\n~~~\n[c](d)":      "~~~md\n```\n[a](b)\n~~~\n[c]({d})",
		"```\n[a](b)\n``` not the end\n[c](d)": "```\n[a](b)\n``` not the end\n[c](d)",
		"[a](":                                 "[a]({}",
		"[图](图.png)。\r\n[b](c)\r\n":            "[图]({图.png})。\r\n[b]({c})\r\n",
	} {
		if got := ReplaceLinks(in, mark); got != want {
			t.Errorf("ReplaceLinks(%q)\n got %q\nwant %q", in, got, want)
		}
		if got := ReplaceLinks(in, func(s string) string { return s }); got != in {
			t.Errorf("ReplaceLinks changed %q to %q", in, got)
		}
	}
}

func TestLocalPath(t *testing.T) {
	var got []string
	for _, in := range []string{
		"./a.png", "file:///w/a%20b.png", "/w/a.png", "a%zz.png",
		"", "#top", "https://x.test/a.png", "mention://agent/1", "mailto:a@x.test",
	} {
		if p, ok := LocalPath(in); ok {
			got = append(got, p)
		}
	}
	if want := []string{"./a.png", "/w/a b.png", "/w/a.png", "a%zz.png"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}
