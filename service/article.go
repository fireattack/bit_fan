package service

import (
	"fmt"
	"html"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"bit_fan/config"
	"bit_fan/dal"
	"bit_fan/utils"
)

// exportArticles 把某站点的全部記事各写成一份 HTML（放在 <fc>/articles/ 下，
// 与配图同目录，图片用相对路径引用），并生成 index.html 方便浏览。
// 编号按发布时间从旧到新递增（最旧 001），新記事只会往后加号，旧文件编号不变。
func (s *Syncer) exportArticles(owner *dal.Owner) error {
	articles, err := dal.ListArticles(owner.Code)
	if err != nil {
		return err
	}
	if len(articles) == 0 {
		return nil
	}
	dir := filepath.Join(s.mediaRoot(), owner.DirName, "articles")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	entries := make([]indexEntry, 0, len(articles))
	current := map[string]bool{}
	for i := range articles {
		a := &articles[i]
		media, err := dal.MediaBySource("article", a.ID)
		if err != nil {
			return err
		}
		local := localMediaMap(media)
		no := i + 1
		name := articleFileName(a, no)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(renderArticle(a, no, local)), 0o644); err != nil {
			return err
		}
		current[name] = true
		entries = append(entries, indexEntry{
			No:         no,
			FileName:   name,
			Title:      a.Title,
			Time:       articleTimeText(a),
			Tag:        a.Tag,
			Scope:      scopeLabel(a),
			NeedCourse: needCourse(a),
		})
	}
	// 列表页按时间倒序展示（最新在上），编号保持不变。
	for l, r := 0, len(entries)-1; l < r; l, r = l+1, r-1 {
		entries[l], entries[r] = entries[r], entries[l]
	}
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(renderIndex(owner, entries)), 0o644); err != nil {
		return err
	}
	if removed := removeStaleArticleHTML(dir, current); removed > 0 {
		s.logf("  清理旧記事 HTML %d 份", removed)
	}
	s.logf("  記事 HTML %d 份 → %s", len(entries), dir)
	return nil
}

// reArticleHTML 匹配本程序生成的記事 HTML 文件名（含带编号与旧的无编号两种）。
var reArticleHTML = regexp.MustCompile(`^(\d{3}_)?\d{8}_\d{6}_.+\.html$`)

// removeStaleArticleHTML 删除重新编号或改标题后遗留的旧文件。
func removeStaleArticleHTML(dir string, current map[string]bool) int {
	files, err := filepath.Glob(filepath.Join(dir, "*.html"))
	if err != nil {
		return 0
	}
	removed := 0
	for _, f := range files {
		base := filepath.Base(f)
		if current[base] || !reArticleHTML.MatchString(base) {
			continue
		}
		if err := os.Remove(f); err == nil {
			removed++
		}
	}
	return removed
}

// mediaRoot 返回媒体根目录。
func (s *Syncer) mediaRoot() string {
	if s.Downloader != nil {
		return s.Downloader.Root
	}
	return config.MediaRoot()
}

// localMediaMap 建立「去掉 query 的 URL → 本地相对路径」映射，只收录确实存在的文件。
func localMediaMap(media []dal.Media) map[string]string {
	out := map[string]string{}
	for _, m := range media {
		if m.LocalPath == "" || m.FileName == "" || m.URLKey == "" {
			continue
		}
		if !utils.FileExists(m.LocalPath) {
			continue
		}
		// SubDir 形如 articles 或 articles/body_images，这里转成相对 articles/ 的路径。
		out[m.URLKey] = path.Join(strings.TrimPrefix(m.SubDir, "articles"), m.FileName)
	}
	return out
}

// articleFileName 生成 <编号>_yyyyMMdd_HHmmss_<标题>.html。
func articleFileName(a *dal.Article, no int) string {
	title := strings.TrimSpace(a.Title)
	if title == "" {
		title = fmt.Sprintf("article_%d", a.ID)
	}
	return fmt.Sprintf("%03d_", no) +
		utils.TimePrefix(utils.ParseTimeOr(a.PublishedAt, time.Time{})) + utils.SanitizeName(title) + ".html"
}

func articleTimeText(a *dal.Article) string {
	t, err := utils.ParseTime(a.PublishedAt)
	if err != nil {
		return a.PublishedAt
	}
	return t.In(utils.JST).Format("2006-01-02 15:04:05")
}

func scopeLabel(a *dal.Article) string {
	if a.DisclosureScopeCode == "" || a.DisclosureScopeCode == "all" {
		return "公开"
	}
	if a.Authorized {
		return "会员内容（已授权）"
	}
	return "会员内容（未授权）"
}

// needCourse 返回「需要更高会员等级」的提醒文字；已授权或公开内容返回空。
func needCourse(a *dal.Article) string {
	if a.Authorized {
		return ""
	}
	if a.RestrictCourseName != "" {
		return "需要 " + a.RestrictCourseName
	}
	return "需要更高会员等级"
}

type indexEntry struct {
	No         int
	FileName   string
	Title      string
	Time       string
	Tag        string
	Scope      string
	NeedCourse string
}

const pageCSS = `body{margin:0;padding:24px 16px;font-family:-apple-system,"Segoe UI","Hiragino Sans","Yu Gothic UI",Meiryo,sans-serif;line-height:1.8;color:#1f2328;background:#fff}
main{max-width:760px;margin:0 auto}
h1{font-size:1.5rem;line-height:1.4;margin:0 0 8px}
.meta{color:#57606a;font-size:.9rem;margin:0 0 4px}
.meta a{color:#0969da}
figure{margin:16px 0}
img{max-width:100%;height:auto;border-radius:6px}
.body p{margin:0 0 1em;white-space:pre-wrap;word-break:break-word}
.note{color:#57606a;background:#f6f8fa;border-left:3px solid #d0d7de;padding:8px 12px;border-radius:4px}
.warn{color:#7d4e00;background:#fff8c5;border-left:4px solid #d4a72c;padding:10px 14px;border-radius:4px;margin:12px 0;font-weight:600}
.tag{display:inline-block;font-size:.75rem;padding:1px 6px;border-radius:10px;background:#ddf4ff;color:#0969da;margin-right:6px}
.lock{display:inline-block;font-size:.75rem;padding:1px 6px;border-radius:10px;background:#ffebe9;color:#cf222e;margin-right:6px;font-weight:600}
.scope{font-size:.75rem;color:#57606a}
.no{display:inline-block;min-width:3.2em;font-variant-numeric:tabular-nums;color:#57606a;font-weight:600;margin-right:6px}
ul.list{list-style:none;padding:0;margin:0}
ul.list li{padding:10px 0;border-bottom:1px solid #eaeef2}
ul.list .t{font-size:.85rem;color:#57606a}
ul.list li.locked>a{color:#8c959f}
@media (prefers-color-scheme:dark){body{background:#0d1117;color:#e6edf3}.meta,.scope,.note{color:#9198a1}.note{background:#161b22;border-left-color:#30363d}.warn{color:#e3b341;background:#2d2610;border-left-color:#9e6a03}.tag{background:#13233a;color:#58a6ff}.lock{background:#3d1518;color:#ff7b72}.meta a{color:#58a6ff}ul.list li{border-bottom-color:#21262d}}`

func htmlPage(title, body string) string {
	return "<!DOCTYPE html>\n<html lang=\"ja\">\n<head>\n<meta charset=\"utf-8\">\n" +
		"<meta name=\"viewport\" content=\"width=device-width, initial-scale=1\">\n" +
		"<title>" + html.EscapeString(title) + "</title>\n<style>" + pageCSS + "</style>\n</head>\n<body>\n<main>\n" +
		body + "</main>\n</body>\n</html>\n"
}

// renderArticle 生成单篇記事的 HTML。
func renderArticle(a *dal.Article, no int, local map[string]string) string {
	title := strings.TrimSpace(a.Title)
	if title == "" {
		title = fmt.Sprintf("記事 %d", a.ID)
	}
	var b strings.Builder
	b.WriteString("<h1><span class=\"no\">" + fmt.Sprintf("%03d", no) + "</span>" + html.EscapeString(title) + "</h1>\n")
	b.WriteString("<p class=\"meta\">" + html.EscapeString(articleTimeText(a)) + " JST")
	if a.Tag != "" {
		b.WriteString(" · <span class=\"tag\">" + html.EscapeString(a.Tag) + "</span>")
	}
	b.WriteString(" · " + html.EscapeString(scopeLabel(a)) + "</p>\n")
	if a.PermanentURL != "" {
		b.WriteString("<p class=\"meta\"><a href=\"" + html.EscapeString(a.PermanentURL) +
			"\" target=\"_blank\" rel=\"noreferrer\">原文链接</a></p>\n")
	}
	if need := needCourse(a); need != "" {
		b.WriteString("<p class=\"warn\">⚠ 这篇記事" + html.EscapeString(need) +
			"才能查看，当前账号未授权，正文与配图不可见。</p>\n")
	}
	if rel, ok := local[utils.URLKey(a.ImageURL)]; ok {
		b.WriteString("<figure><img src=\"" + html.EscapeString(rel) + "\" alt=\"\"></figure>\n")
	}
	b.WriteString("<div class=\"body\">\n" + articleBodyHTML(a, local) + "</div>\n")
	return htmlPage(title, b.String())
}

// articleBodyHTML 优先用 body（HTML），否则把 sanitized_body 纯文本转成段落。
func articleBodyHTML(a *dal.Article, local map[string]string) string {
	if strings.TrimSpace(a.Body) != "" {
		// 正文里的 <img> 指向本地已下载文件，下载不到的保留远程地址。
		return reImgSrc.ReplaceAllStringFunc(a.Body, func(tag string) string {
			m := reImgSrc.FindStringSubmatch(tag)
			if len(m) < 2 {
				return tag
			}
			if rel, ok := local[utils.URLKey(m[1])]; ok {
				return strings.Replace(tag, m[1], rel, 1)
			}
			return tag
		})
	}
	text := strings.TrimSpace(a.SanitizedBody)
	if text == "" {
		if !a.Authorized {
			return "<p class=\"note\">未授权内容，正文不可见。</p>\n"
		}
		return "<p class=\"note\">（这篇記事没有正文）</p>\n"
	}
	var b strings.Builder
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		b.WriteString("<p>" + html.EscapeString(line) + "</p>\n")
	}
	return b.String()
}

// renderIndex 生成記事列表页；需要更高会员等级的条目带醒目标记。
func renderIndex(owner *dal.Owner, entries []indexEntry) string {
	locked := 0
	for _, e := range entries {
		if e.NeedCourse != "" {
			locked++
		}
	}
	var b strings.Builder
	b.WriteString("<h1>" + html.EscapeString(owner.Name) + "</h1>\n")
	b.WriteString("<p class=\"meta\">記事 " + fmt.Sprint(len(entries)) + " 篇")
	if locked > 0 {
		b.WriteString(" · <span class=\"lock\">⚠ " + fmt.Sprint(locked) + " 篇需要更高会员等级</span>")
	}
	b.WriteString("</p>\n")
	b.WriteString("<ul class=\"list\">\n")
	for _, e := range entries {
		liClass := ""
		if e.NeedCourse != "" {
			liClass = " class=\"locked\""
		}
		b.WriteString("<li" + liClass + ">")
		b.WriteString("<span class=\"no\">" + fmt.Sprintf("%03d", e.No) + "</span>")
		if e.NeedCourse != "" {
			b.WriteString("<span class=\"lock\">⚠ " + html.EscapeString(e.NeedCourse) + "</span>")
		}
		b.WriteString("<a href=\"" + html.EscapeString(url.PathEscape(e.FileName)) + "\">" +
			html.EscapeString(e.Title) + "</a><br><span class=\"t\">" +
			html.EscapeString(e.Time) + " JST")
		if e.Tag != "" {
			b.WriteString(" · <span class=\"tag\">" + html.EscapeString(e.Tag) + "</span>")
		}
		b.WriteString(" · <span class=\"scope\">" + html.EscapeString(e.Scope) + "</span></span></li>\n")
	}
	b.WriteString("</ul>\n")
	return htmlPage(owner.Name+" 記事一覧", b.String())
}
