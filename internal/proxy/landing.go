package proxy

import (
	"encoding/base64"
	"fmt"
	"html"
	"strings"

	"github.com/reidransom/servd/internal/config"
	"github.com/skip2/go-qrcode"
)

// renderLanding renders the sorted registry with the engine's public site URLs.
// Both engines use the same HTML, escaping, embedded PNGs, and network caveats.
func renderLanding(sites []config.Site, siteURL func(config.Site) string) string {
	var b strings.Builder
	b.WriteString(`<!doctype html><html><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>servd</title>`)
	b.WriteString(`<style>body{font:16px/1.5 system-ui,sans-serif;max-width:640px;margin:3rem auto;padding:0 1rem;color:#222}`)
	b.WriteString(`h1{font-size:1.4rem}a{color:#0a58ca;text-decoration:none}a:hover{text-decoration:underline}`)
	b.WriteString(`ul{padding-left:1.25rem}li{margin:.8rem 0;overflow-wrap:anywhere}.port{color:#888;font-size:.85em}`)
	b.WriteString(`details{display:inline-block;vertical-align:top}details[open]{display:block}summary{cursor:pointer;color:#0a58ca}`)
	b.WriteString(`.qr-image{display:block;max-width:100%;height:auto;image-rendering:pixelated;margin:.75rem 0;background:#fff}`)
	b.WriteString(`.qr-url{display:block}.qr-notice{font-size:.85em;color:#555;max-width:32rem}</style></head><body>`)
	b.WriteString(`<h1>servd &mdash; local sites</h1>`)
	if len(sites) == 0 {
		b.WriteString(`<p>No sites registered yet. Run <code>servd add /path/to/project</code>.</p>`)
	} else {
		b.WriteString("<ul>")
		for _, site := range sites {
			u := siteURL(site)
			b.WriteString("<li><a href=\"" + html.EscapeString(u) + "\">" + html.EscapeString(site.Slug) + "</a> ")
			fmt.Fprintf(&b, `<span class="port">:%d</span> `, site.Port)
			b.WriteString(`<details><summary>QR code</summary>`)
			qr, err := qrcode.New(u, qrcode.Medium)
			var png []byte
			if err == nil {
				// An integer module scale retains the default four-module quiet zone.
				// Even the largest QR version is bounded to 740 pixels per side.
				png, err = qr.PNG(-4)
			}
			if err != nil {
				b.WriteString(`<p>QR code unavailable for this URL.</p>`)
			} else {
				b.WriteString(`<img class="qr-image" src="data:image/png;base64,`)
				b.WriteString(base64.StdEncoding.EncodeToString(png))
				b.WriteString(`" alt="QR code for ` + html.EscapeString(u) + `">`)
			}
			b.WriteString(`<a class="qr-url" href="` + html.EscapeString(u) + `">` + html.EscapeString(u) + `</a>`)
			b.WriteString(`<p class="qr-notice">The scanning device needs network and DNS access to this address. Localhost and loopback addresses refer to the scanning device itself.`)
			if strings.HasPrefix(u, "https://") {
				b.WriteString(` HTTPS also requires manually trusting this servd instance's internal CA on that client.`)
			}
			b.WriteString(`</p></details>`)
			b.WriteString("</li>")
		}
		b.WriteString("</ul>")
	}
	b.WriteString("</body></html>")
	return b.String()
}
