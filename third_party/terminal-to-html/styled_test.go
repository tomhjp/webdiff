package terminal

import (
	"reflect"
	"testing"
)

func TestStyledLines(t *testing.T) {
	s, err := NewScreen()
	if err != nil {
		t.Fatal(err)
	}
	s.Write([]byte("plain \x1b[31mred\x1b[0m \x1b[1;38;5;200mbold\x1b[0m   \n" +
		"\x1b[48;2;1;2;3mbg  \x1b[0m\n" +
		"\x1b]8;;https://x.test/\x1b\\link\x1b]8;;\x1b\\ \x1b[92mbright\x1b[0m\n" +
		"\n" +
		"last"))
	got := s.StyledLines()
	want := []StyledLine{
		{
			{Text: "plain "},
			{Text: "red", Style: RunStyle{FG: Color{Kind: ColorIndexed, Value: 1}}},
			{Text: " "},
			{Text: "bold", Style: RunStyle{FG: Color{Kind: ColorIndexed, Value: 200}, Bold: true}},
		},
		{
			{Text: "bg  ", Style: RunStyle{BG: Color{Kind: ColorRGB, Value: 0x010203}}},
		},
		{
			{Text: "link", Link: "https://x.test/"},
			{Text: " "},
			{Text: "bright", Style: RunStyle{FG: Color{Kind: ColorIndexed, Value: 10}}},
		},
		nil,
		{
			{Text: "last"},
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got\n%#v\nwant\n%#v", got, want)
	}
}
