package textproc

import (
	"reflect"
	"sync"
	"testing"
)

func TestConverter(t *testing.T) {
	tests := []struct {
		name   string
		config string
		in     string
		want   string
	}{
		{"s2twp", "s2twp", "我们用鼠标打开软件", "我們用滑鼠開啟軟體"},
		{"s2twp keeps traditional", "s2twp", "我們用滑鼠開啟軟體", "我們用滑鼠開啟軟體"},
		{"s2twp keeps latin", "s2twp", "OK, 123.", "OK, 123."},
		{"config is case-insensitive", " S2TWP ", "软件", "軟體"},
		{"s2t", "s2t", "鼠标", "鼠標"},
		{"empty config passes through", "", "我们用鼠标", "我们用鼠标"},
		{"none passes through", "none", "我们用鼠标", "我们用鼠标"},
		{"empty text", "s2twp", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := NewConverter(tt.config)
			if err != nil {
				t.Fatal(err)
			}
			if got := c.Convert(tt.in); got != tt.want {
				t.Fatalf("Convert(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestNewConverterUnknown(t *testing.T) {
	if _, err := NewConverter("bogus"); err == nil {
		t.Fatal("want error for unknown config")
	}
}

func TestConverterNil(t *testing.T) {
	var c *Converter
	if got := c.Convert("鼠标"); got != "鼠标" {
		t.Fatalf("nil converter changed text: %q", got)
	}
	if c.Config() != "" {
		t.Fatal("nil converter has a config")
	}
}

func TestConverterConcurrent(t *testing.T) {
	c, err := NewConverter("s2twp")
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan string, 32)
	for range 32 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if got := c.Convert("我们用鼠标打开软件"); got != "我們用滑鼠開啟軟體" {
				errs <- got
			}
		}()
	}
	wg.Wait()
	close(errs)
	for got := range errs {
		t.Errorf("concurrent Convert = %q", got)
	}
}

func TestConvertForLanguage(t *testing.T) {
	c, err := NewConverter("s2twp")
	if err != nil {
		t.Fatal(err)
	}
	const in = "我们用鼠标打开软件"
	const conv = "我們用滑鼠開啟軟體"
	tests := []struct {
		name     string
		c        *Converter
		language string
		want     string
	}{
		{"zh", c, "zh", conv},
		{"zh-TW", c, "zh-TW", conv},
		{"upper case", c, "ZH", conv},
		{"zh-Hant", c, "zh-Hant", conv},
		{"en", c, "en", in},
		{"empty language", c, "", in},
		{"japanese", c, "ja", in},
		{"nil converter", nil, "zh", in},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ConvertForLanguage(tt.c, tt.language, in); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestSplitSentences(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{"chinese", "你好。今天天氣很好！要出門嗎？", []string{"你好。", "今天天氣很好！", "要出門嗎？"}},
		{"punctuation run stays together", "真的？！太好了。", []string{"真的？！", "太好了。"}},
		{"ascii run", "Really?!? Yes!", []string{"Really?!?", "Yes!"}},
		{"newline", "第一行\n第二行", []string{"第一行", "第二行"}},
		{"crlf and blank lines", "第一行\r\n\r\n第二行\r\n", []string{"第一行", "第二行"}},
		{"trim and drop empty", "  好的。  \n\n 再見！ ", []string{"好的。", "再見！"}},
		{"english", "Hello! How are you? Fine.", []string{"Hello!", "How are you?", "Fine."}},
		{"semicolon", "第一；第二", []string{"第一；", "第二"}},
		{"closing quote stays", "他說：「你好！」然後走了。", []string{"他說：「你好！」", "然後走了。"}},
		{"no terminator", "沒有標點的句子", []string{"沒有標點的句子"}},
		{"short piece merges into previous", "你說什麼？\n啊\n我沒聽清楚。", []string{"你說什麼？啊", "我沒聽清楚。"}},
		{"lone punctuation line merges", "你好\n！", []string{"你好！"}},
		{"short latin piece merges with a space", "OK!\nx", []string{"OK! x"}},
		{"short first piece merges into next", "A\nHello there.", []string{"A Hello there."}},
		{"two-rune piece stays", "好。嗯。", []string{"好。", "嗯。"}},
		{"only a short piece", "嗯", []string{"嗯"}},
		{"empty", "", nil},
		{"only whitespace", "  \n \t\n", nil},
		{"full-width space trimmed", "　你好。　", []string{"你好。"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := SplitSentences(tt.in)
			if len(got) == 0 && len(tt.want) == 0 {
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Fatalf("SplitSentences(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestHallucinationFilter(t *testing.T) {
	f := NewHallucinationFilter(DefaultBlocklist)
	tests := []struct {
		name string
		text string
		want bool
	}{
		{"exact", "謝謝觀看", true},
		{"with punctuation", "謝謝觀看！", true},
		{"with whitespace and punctuation", "  謝 謝 觀 看 。 ", true},
		{"repeated twice", "謝謝觀看謝謝觀看", true},
		{"repeated with punctuation", "謝謝觀看。謝謝觀看。謝謝觀看。", true},
		{"english any case", "THANK YOU FOR WATCHING!!", true},
		{"english with period", "Thanks for watching.", true},
		{"amara", "字幕由Amara.org社區提供", true},
		{"amara spaced", "字幕由 Amara.org 社區提供", true},
		{"mingjing without spaces", "請不吝點贊訂閱轉發打賞支持明鏡與點點欄目", true},
		{"mingjing simplified", "请不吝点赞、订阅、转发、打赏支持明镜与点点栏目", true},
		{"empty", "", true},
		{"only punctuation", "。。。", true},
		{"only symbols", "♪♪ ~", true},
		{"only whitespace", " \t\n", true},
		{"unrelated sentence", "我等一下就到", false},
		{"contains an entry", "謝謝觀看這部影片", false},
		{"prefix of an entry", "謝謝", false},
		{"entry plus extra", "謝謝觀看謝謝", false},
		{"real english", "Thank you for calling me", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := f.Match(tt.text); got != tt.want {
				t.Fatalf("Match(%q) = %v, want %v", tt.text, got, tt.want)
			}
		})
	}
}

func TestHallucinationFilterCustom(t *testing.T) {
	f := NewHallucinationFilter([]string{"Bye.", "", "!!!"})
	if !f.Match("bye bye") {
		t.Error("custom entry repeated not matched")
	}
	if f.Match("謝謝觀看") {
		t.Error("default entry matched by a custom filter")
	}
	var nilFilter *HallucinationFilter
	if !nilFilter.Match(" ") || nilFilter.Match("謝謝觀看") {
		t.Error("nil filter should match only empty text")
	}
	if !NewHallucinationFilter(nil).Match("") {
		t.Error("empty filter should match empty text")
	}
}
