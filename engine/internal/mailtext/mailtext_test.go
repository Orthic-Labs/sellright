package mailtext

import "testing"

func TestBodyIsPlainText(t *testing.T) {
	for _, c := range []struct{ name, markup, want string }{
		{"a link keeps every parameter", `<p><a href="https://shop.example/orders/1008?rt=x&amp;pay=balance">Pay the balance</a></p>`,
			"Pay the balance (https://shop.example/orders/1008?rt=x&pay=balance)"},
		{"a name with signs in it", `<p>Salt &amp; Co &lt;hello&gt; &quot;hi&quot;</p>`, `Salt & Co <hello> "hi"`},
		{"what a customer typed as an entity stays what they typed", `<p>&amp;amp;</p>`, "&amp;"},
		{"markup a customer typed is their text, not a tag", `<p>&lt;a href=&quot;https://x.example&quot;&gt;y&lt;/a&gt;</p>`, `<a href="https://x.example">y</a>`},
		{"lists and paragraphs", `<h2>One</h2><ul><li>A &amp; B</li><li>C</li></ul><p>End</p>`, "One\n\n• A & B\n• C\n\nEnd"},
	} {
		if got := Body(c.markup); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}
