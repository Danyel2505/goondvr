package view

import (
	"html/template"
	"strings"
)

// Langs are the languages of the web page; "es" is Latin American Spanish.
// The English text is written in the templates and is also the key of the
// translation, so a phrase that has no translation shows in English.
var Langs = [...]string{"en", "es"}

// Lang returns the language code for s ("es", "es-MX", "es-419"... are Spanish), English for anything else.
func Lang(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "es" || strings.HasPrefix(s, "es-") {
		return "es"
	}
	return "en"
}

// LangFromAccept picks the language from an Accept-Language header (its first language counts).
func LangFromAccept(h string) string {
	first, _, _ := strings.Cut(h, ",")
	first, _, _ = strings.Cut(first, ";")
	return Lang(first)
}

// T translates one phrase of a template. The result is markup written by us (it may contain entities).
func T(lang, key string) template.HTML {
	if lang == "es" {
		if v, ok := esText[key]; ok {
			return template.HTML(v)
		}
	}
	return template.HTML(key)
}
