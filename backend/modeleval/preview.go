package modeleval

import (
	"bytes"
	"html/template"
	"strings"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// PreviewCSP 预览响应头与注入页内的 CSP：不允许脚本、外部资源与被嵌入到其他站点。
const PreviewCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; frame-ancestors 'self'"

// previewInnerCSP 注入到模型 HTML 的 meta CSP（meta 不支持 frame-ancestors，改加 form-action / base-uri）。
const previewInnerCSP = "default-src 'none'; style-src 'unsafe-inline'; img-src data:; font-src data:; form-action 'none'; base-uri 'none'"

// maxPreviewBytes 预览 HTML 上限，超出截断并标注。
const maxPreviewBytes = 256 << 10

// 整个删除（含子节点）的元素：脚本、嵌入、导航与外部资源载体。
var previewDropElements = map[atom.Atom]bool{
	atom.Script: true, atom.Noscript: true, atom.Iframe: true, atom.Frame: true, atom.Frameset: true,
	atom.Object: true, atom.Embed: true, atom.Applet: true, atom.Base: true, atom.Link: true,
}

// previewURLAttrs 可能加载或跳转外部地址的属性：只保留 data: 与页内锚点（#id，SVG <use> 常用）。
var previewURLAttrs = map[string]bool{
	"src": true, "srcset": true, "href": true, "xlink:href": true, "action": true, "formaction": true,
	"poster": true, "background": true, "ping": true, "data": true, "codebase": true, "cite": true,
	"longdesc": true, "manifest": true, "lowsrc": true, "dynsrc": true,
}

// SanitizePreviewHTML 服务端清洗模型 HTML，并在 head 最前面注入 meta CSP。返回清洗结果与是否截断。
// 这是 sandbox="" 与响应头 CSP 之外的第三重防护：meta refresh 导航等不受 sandbox 限制的行为在这里去掉。
func SanitizePreviewHTML(src string) (string, bool) {
	truncated := false
	if len(src) > maxPreviewBytes {
		src, _ = truncateBytes(src, maxPreviewBytes)
		truncated = true
	}
	doc, err := html.Parse(strings.NewReader(src))
	if err != nil {
		// html.Parse 对任意输入都容错，这里只防御 io 错误：退化为纯文本展示
		return "<!doctype html><html><head>" + cspMeta() + "</head><body><pre>" + template.HTMLEscapeString(src) + "</pre></body></html>", truncated
	}
	sanitizeNode(doc)
	head := findElement(doc, atom.Head)
	if head != nil {
		meta := &html.Node{Type: html.ElementNode, DataAtom: atom.Meta, Data: "meta", Attr: []html.Attribute{
			{Key: "http-equiv", Val: "Content-Security-Policy"}, {Key: "content", Val: previewInnerCSP},
		}}
		head.InsertBefore(meta, head.FirstChild)
	}
	if truncated {
		if body := findElement(doc, atom.Body); body != nil {
			note := &html.Node{Type: html.ElementNode, DataAtom: atom.Div, Data: "div", Attr: []html.Attribute{
				{Key: "style", Val: "position:fixed;left:0;right:0;bottom:0;padding:4px 8px;background:#fde68a;color:#78350f;font:12px sans-serif"},
			}}
			note.AppendChild(&html.Node{Type: html.TextNode, Data: "预览内容超过 256KB，已截断"})
			body.AppendChild(note)
		}
	}
	var buf bytes.Buffer
	if err := html.Render(&buf, doc); err != nil {
		return "", truncated
	}
	return buf.String(), truncated
}

func cspMeta() string {
	return `<meta http-equiv="Content-Security-Policy" content="` + previewInnerCSP + `">`
}

func findElement(n *html.Node, a atom.Atom) *html.Node {
	if n.Type == html.ElementNode && n.DataAtom == a {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if f := findElement(c, a); f != nil {
			return f
		}
	}
	return nil
}

func dropElement(n *html.Node) bool {
	name := strings.ToLower(n.Data)
	// SVG 内的 <script> 没有 HTML atom，按名字判断
	if previewDropElements[n.DataAtom] || name == "script" || name == "portal" {
		return true
	}
	if n.DataAtom == atom.Meta {
		// 去掉 http-equiv（refresh 跳转、改写 CSP 等），保留 charset / viewport
		for _, a := range n.Attr {
			if strings.EqualFold(a.Key, "http-equiv") {
				return true
			}
		}
	}
	return false
}

func sanitizeNode(n *html.Node) {
	for c := n.FirstChild; c != nil; {
		next := c.NextSibling
		if c.Type == html.ElementNode && dropElement(c) {
			n.RemoveChild(c)
		} else {
			if c.Type == html.ElementNode {
				c.Attr = sanitizeAttrs(c)
			}
			sanitizeNode(c)
		}
		c = next
	}
}

func sanitizeAttrs(n *html.Node) []html.Attribute {
	out := n.Attr[:0]
	isLink := n.DataAtom == atom.A || n.DataAtom == atom.Area
	for _, a := range n.Attr {
		key := strings.ToLower(a.Key)
		if a.Namespace != "" {
			key = strings.ToLower(a.Namespace) + ":" + key
		}
		switch {
		case strings.HasPrefix(key, "on"):
			continue
		case key == "target" || key == "formtarget" || key == "srcdoc" || key == "http-equiv":
			continue
		case isLink && (key == "href" || key == "xlink:href"):
			// <a>/<area> 的链接一律去掉，避免点击导航
			continue
		case previewURLAttrs[key] || strings.HasSuffix(key, ":href"):
			if !safePreviewURL(a.Val) {
				continue
			}
		}
		out = append(out, a)
	}
	return out
}

// safePreviewURL 只允许页内锚点与图片 / 字体类 data:（不允许 data:text/html 之类可作为导航目标的类型）。
func safePreviewURL(v string) bool {
	v = strings.TrimSpace(v)
	if strings.HasPrefix(v, "#") {
		return true
	}
	lower := strings.ToLower(v)
	for _, p := range []string{"data:image/", "data:font/", "data:application/font-", "data:application/x-font-"} {
		if strings.HasPrefix(lower, p) {
			return true
		}
	}
	return false
}

// previewWrapperTmpl 包装页：模型 HTML 只出现在 sandbox="" 的 srcdoc 里（不透明源，不执行脚本、表单、导航）。
var previewWrapperTmpl = template.Must(template.New("preview").Parse(`<!doctype html>
<html><head><meta charset="utf-8"><meta name="referrer" content="no-referrer"><title>HTML 预览</title>
<style>html,body{margin:0;height:100%;background:#fff}iframe{display:block;border:0;width:100%;height:100%}</style>
</head><body><iframe sandbox="" referrerpolicy="no-referrer" title="模型输出预览" srcdoc="{{.}}"></iframe></body></html>
`))

// RenderPreviewPage 生成预览包装页（srcdoc 属性值由 html/template 转义）。
func RenderPreviewPage(sanitized string) (string, error) {
	var buf bytes.Buffer
	if err := previewWrapperTmpl.Execute(&buf, sanitized); err != nil {
		return "", err
	}
	return buf.String(), nil
}
