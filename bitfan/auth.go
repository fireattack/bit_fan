package bitfan

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"bit_fan/config"
)

// ErrNoSession 表示本地没有可复用的长期凭证。
var ErrNoSession = errors.New("本地没有可复用的会话（session.json 缺少 _bitfan_session）")

// ErrSessionExpired 表示长期凭证也已失效，需要重新登录。
var ErrSessionExpired = errors.New("会话已失效，需要重新登录")

// JWTExpiry 解析 jwt 载荷里的 exp（Unix 秒）。
func JWTExpiry(jwt string) (int64, error) {
	parts := strings.Split(jwt, ".")
	if len(parts) < 2 {
		return 0, errors.New("不是合法的 jwt")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		// 兼容带 padding 的写法
		payload, err = base64.URLEncoding.DecodeString(parts[1])
		if err != nil {
			return 0, err
		}
	}
	var claims struct {
		Exp int64 `json:"exp"`
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return 0, err
	}
	if claims.Exp == 0 {
		return 0, errors.New("jwt 没有 exp")
	}
	return claims.Exp, nil
}

// AuthorizeURL 生成 OAuth 授权地址（登录流程第 1 步用）。
func AuthorizeURL(state string) (string, string, error) {
	if state == "" {
		var err error
		state, err = newState()
		if err != nil {
			return "", "", err
		}
	}
	q := url.Values{}
	q.Set("client_id", config.ClientID)
	q.Set("redirect_uri", config.RedirectURI)
	q.Set("response_type", "code")
	q.Set("scope", config.Scope)
	q.Set("state", state)
	q.Set("app", config.AppName)
	q.Set("layout_type", config.LayoutType)
	return config.BaseURL + "/oauth/authorize?" + q.Encode(), state, nil
}

func newState() (string, error) {
	// 与 App 抓包一致的大写 UUID 形态。
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	const hexDigits = "0123456789ABCDEF"
	h := make([]byte, 32)
	for i, v := range b {
		h[i*2] = hexDigits[v>>4]
		h[i*2+1] = hexDigits[v&0x0f]
	}
	s := string(h)
	return fmt.Sprintf("%s-%s-%s-%s-%s", s[0:8], s[8:12], s[12:16], s[16:20], s[20:32]), nil
}

var reAuthenticityToken = regexp.MustCompile(`name="authenticity_token"\s+value="([^"]+)"`)

func extractAuthenticityToken(html []byte) (string, error) {
	m := reAuthenticityToken.FindSubmatch(html)
	if len(m) < 2 {
		return "", errors.New("登录页未找到 authenticity_token，页面结构可能已变更")
	}
	return string(m[1]), nil
}

// Login 用邮箱 + 密码完成网页登录，并把会话 cookie 落盘。
//
// 流程与浏览器一致：
//  1. GET /oauth/authorize   → 302 到 /users/sign_in，并下发 _bitfan_session
//  2. GET /users/sign_in     → 取 authenticity_token
//  3. POST /users/sign_in    → 必须带 Origin / Referer，否则 400
//  4. GET /oauth/authorize   → 302 到 bitfanuser://login?code=...（仅用于校验登录成功）
//  5. GET /mypage            → 服务端通过 Set-Cookie 下发 jwt
//
// 注意：授权地址不带浏览器 UA 会被 nginx 403。
func (c *Client) Login(email, password string) error {
	email = strings.TrimSpace(email)
	password = strings.TrimSpace(password)
	if email == "" || password == "" {
		return errors.New("邮箱或密码为空")
	}

	authURL, state, err := AuthorizeURL("")
	if err != nil {
		return err
	}

	// 1. 触发 authorize，拿到会话 cookie
	resp, _, err := c.WebRequest(http.MethodGet, authURL, nil, nil)
	if err != nil {
		return fmt.Errorf("请求授权地址失败: %v", err)
	}
	if resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusSeeOther {
		return fmt.Errorf("授权地址返回意外状态: %s（若为 403，请检查 web_user_agent 是否为浏览器 UA）", resp.Status)
	}

	// 2. 拉登录页，取 CSRF token
	signInURL := resp.Header.Get("Location")
	if signInURL == "" {
		signInURL = config.BaseURL + "/users/sign_in?layout_type=" + url.QueryEscape(config.LayoutType) +
			"&app=" + url.QueryEscape(config.AppName)
	} else if strings.HasPrefix(signInURL, "/") {
		signInURL = config.BaseURL + signInURL
	}

	resp, body, err := c.WebRequest(http.MethodGet, signInURL, nil, nil)
	if err != nil {
		return fmt.Errorf("请求登录页失败: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("登录页返回异常状态: %s", resp.Status)
	}
	token, err := extractAuthenticityToken(body)
	if err != nil {
		return err
	}

	// 3. 提交账号密码
	form := url.Values{}
	form.Set("authenticity_token", token)
	form.Set("user[email]", email)
	form.Set("user[password]", password)

	postURL := config.BaseURL + "/users/sign_in?app=" + url.QueryEscape(config.AppName) +
		"&layout_type=" + url.QueryEscape(config.LayoutType)
	resp, body, err = c.WebRequest(http.MethodPost, postURL, form, map[string]string{
		"Origin":  config.BaseURL,
		"Referer": signInURL,
	})
	if err != nil {
		return fmt.Errorf("提交登录失败: %v", err)
	}
	switch {
	case resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusSeeOther:
		if strings.Contains(resp.Header.Get("Location"), "/users/sign_in") {
			return errors.New("登录失败：邮箱或密码不正确，或账号需要额外验证")
		}
	case resp.StatusCode == http.StatusOK:
		if hint := loginErrorHint(body); hint != "" {
			return fmt.Errorf("登录失败：%s", hint)
		}
		return errors.New("登录失败：服务端未跳转，请检查账号密码")
	default:
		return fmt.Errorf("登录提交返回异常状态: %s", resp.Status)
	}

	// 4. 再走一次 authorize，确认登录态生效（code 本身用不到）
	resp, _, err = c.WebRequest(http.MethodGet, authURL, nil, nil)
	if err != nil {
		return fmt.Errorf("登录后请求授权地址失败: %v", err)
	}
	if resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusSeeOther {
		return fmt.Errorf("登录后授权返回意外状态: %s", resp.Status)
	}
	if loc := resp.Header.Get("Location"); loc != "" {
		if _, _, err := parseCodeCallback(loc, state); err != nil {
			return err
		}
	}

	// 5. 拿 jwt
	if err := c.RefreshJWT(true); err != nil {
		return err
	}

	config.Sess.LoginAt = time.Now().Format(time.RFC3339)
	if err := config.SaveSession(); err != nil {
		return err
	}
	return nil
}

var reLoginError = regexp.MustCompile(`(?s)<div[^>]*class="[^"]*(?:alert|error)[^"]*"[^>]*>(.*?)</div>`)
var reTag = regexp.MustCompile(`<[^>]+>`)

func loginErrorHint(body []byte) string {
	m := reLoginError.FindSubmatch(body)
	if len(m) < 2 {
		return ""
	}
	text := strings.TrimSpace(stripTags(string(m[1])))
	if text == "" {
		return ""
	}
	return truncate(text, 200)
}

func stripTags(s string) string {
	s = reTag.ReplaceAllString(s, " ")
	s = strings.NewReplacer("&nbsp;", " ", "&amp;", "&", "&lt;", "<", "&gt;", ">", "&#39;", "'", "&quot;", "\"").Replace(s)
	return strings.Join(strings.Fields(s), " ")
}

func parseCodeCallback(callbackURL, wantState string) (string, string, error) {
	raw := strings.TrimSpace(callbackURL)
	if raw == "" {
		return "", "", errors.New("回调地址为空")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return "", "", fmt.Errorf("回调地址无法解析: %v", err)
	}
	q := u.Query()
	if errCode := q.Get("error"); errCode != "" {
		return "", "", fmt.Errorf("授权失败: %s %s", errCode, q.Get("error_description"))
	}
	code := q.Get("code")
	if code == "" {
		return "", "", errors.New("回调地址缺少 code（登录态可能未生效）")
	}
	state := q.Get("state")
	if wantState != "" && state != "" && state != wantState {
		return "", "", fmt.Errorf("state 不一致: 期望 %s，实际 %s", wantState, state)
	}
	return code, state, nil
}

// RefreshJWT 用 _bitfan_session 换一个新的 jwt。
//
// 任意一个 bitfan.id 页面都会重新签发 jwt，并把会话 cookie 续期 7 天，
// 因此只要 7 天内跑过一次，长期凭证就不会过期。
func (c *Client) RefreshJWT(force bool) error {
	if !config.HasSession() {
		return ErrNoSession
	}
	if !force {
		if jwt := config.Cookie(config.JWTCookieName); jwt != "" {
			if exp, err := JWTExpiry(jwt); err == nil && exp > time.Now().Unix()+120 {
				return nil
			}
		}
	}

	// 清掉旧 jwt，避免请求里带一个已过期的值。
	if force {
		delete(config.Sess.Cookies, config.JWTCookieName)
	}

	resp, body, err := c.WebRequest(http.MethodGet, config.BaseURL+"/", nil, nil)
	if err != nil {
		return fmt.Errorf("刷新 jwt 失败: %v", err)
	}
	if resp.StatusCode == http.StatusFound || resp.StatusCode == http.StatusSeeOther {
		if strings.Contains(resp.Header.Get("Location"), "/users/sign_in") {
			return ErrSessionExpired
		}
	}
	if resp.StatusCode >= 400 {
		return fmt.Errorf("刷新 jwt 失败：%s %s", resp.Status, truncate(string(body), 200))
	}

	jwt := config.Cookie(config.JWTCookieName)
	if jwt == "" {
		return ErrSessionExpired
	}
	exp, err := JWTExpiry(jwt)
	if err != nil {
		return fmt.Errorf("新 jwt 无法解析: %v", err)
	}
	config.Sess.JWTExp = exp
	config.Sess.LastRefreshAt = time.Now().Format(time.RFC3339)
	if err := config.SaveSession(); err != nil {
		return err
	}
	if c.Debug {
		fmt.Printf("[debug] jwt 已续签，有效期至 %s\n", time.Unix(exp, 0).Format("2006-01-02 15:04:05"))
	}
	return nil
}

// KeepAlive 主动访问一次主站，让服务端重新签发 jwt 并把 _bitfan_session 续期 7 天。
// live 模式每轮调用一次，保证长期凭证不会过期。
func (c *Client) KeepAlive() error { return c.RefreshJWT(true) }

// EnsureAuth 保证可以访问 API：
//  1. 有未过期的 jwt → 直接用；
//  2. 有 _bitfan_session → 换新 jwt；
//  3. 会话失效但 config.yaml 里有账号密码 → 自动重新登录；
//  4. 否则返回需要登录的错误。
func (c *Client) EnsureAuth() error {
	if jwt := config.Cookie(config.JWTCookieName); jwt != "" {
		if exp, err := JWTExpiry(jwt); err == nil && exp > time.Now().Unix()+120 {
			return nil
		}
	}
	if config.HasSession() {
		err := c.RefreshJWT(true)
		if err == nil {
			return nil
		}
		if !errors.Is(err, ErrSessionExpired) && !errors.Is(err, ErrNoSession) {
			return err
		}
	}
	if config.HasCredentials() {
		fmt.Println("会话已失效，使用 config.yaml 中的账号密码重新登录 ...")
		if err := c.Login(config.Conf.Email, config.Conf.Password); err != nil {
			return fmt.Errorf("自动重新登录失败: %v", err)
		}
		return nil
	}
	if config.HasSession() {
		return ErrSessionExpired
	}
	return ErrNoSession
}
