package main

import (
	"bytes"

	"github.com/veyraco/fingers/dialect"
)

// plainMark is the cache mark with the lifetime of the provider, as the request families write it. The marks that move from
// request to request are of this kind; the long one stays where it is, so it is compared like any other byte. The text cannot
// stand inside of a string: its quotes would be escaped there.
const plainMark = `,"cache_control":{"type":"ephemeral"}`

// request is a request as the cache of a provider sees it.
type request struct {
	stable []byte // the sections before the messages
	// cached is the messages up to the last mark, or up to the last message where the provider caches without marks. The
	// marks that move are taken out: they say what is cached and are not a part of it.
	cached []byte
	// messages is all messages in the same form.
	messages []byte
}

func newRequest(content dialect.Content) *request {
	r := &request{}
	for _, s := range content.Sections {
		data := bytes.Join(s.Data, nil)
		if s.Name != dialect.SectionMessages {
			r.stable = append(r.stable, data...)
			continue
		}
		mark := []byte(plainMark)
		last := bytes.LastIndex(data, mark)
		if last < 0 {
			last = len(data) - len("]")
		}
		r.cached = bytes.ReplaceAll(data[:last], mark, nil)
		r.messages = bytes.ReplaceAll(data, mark, nil)
	}
	return r
}

func (r *request) sameStable(before *request) bool { return bytes.Equal(r.stable, before.stable) }

// follows reports whether the provider finds everything in its cache that it wrote for the request before.
func (r *request) follows(before *request) bool {
	return r.sameStable(before) && bytes.HasPrefix(r.messages, before.cached)
}

func size(content dialect.Content) (n int) {
	for _, s := range content.Sections {
		for _, b := range s.Data {
			n += len(b)
		}
	}
	return n
}

// pictures counts the pictures of a request in either family. The text cannot stand inside of a string, as with plainMark.
func pictures(content dialect.Content) (n int) {
	for _, s := range content.Sections {
		if s.Name != dialect.SectionMessages {
			continue
		}
		data := bytes.Join(s.Data, nil)
		n += bytes.Count(data, []byte(`"type":"image"`)) + bytes.Count(data, []byte(`"type":"image_url"`))
	}
	return n
}

// tokens is a made-up count: a word costs a token for every five letters, any other sign one, a space nothing, and a picture
// as much as about a megapixel. So the tokens of a byte differ between text, JSON and pictures, as they do for a real model.
func tokens(content dialect.Content) (n int) {
	const letters, picture, longest = 5, 1500, 4096
	word := 0
	end := func() {
		if word > longest {
			n += picture
		} else {
			n += (word + letters - 1) / letters
		}
		word = 0
	}
	for _, s := range content.Sections {
		for _, b := range s.Data {
			for _, sign := range b {
				switch {
				case sign|0x20 >= 'a' && sign|0x20 <= 'z', sign >= '0' && sign <= '9', sign == '+', sign == '/':
					word++
				case sign == ' ':
					end()
				default:
					end()
					n++
				}
			}
		}
	}
	end()
	return n
}
