package web

import (
	"net"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"m365-copilot2api/internal/outbound"
)

type proxy_import_issue struct {
	Line    int    `json:"line"`
	Message string `json:"message"`
}

func parse_proxy_import(raw []string, existing []string) (added []string, duplicates int, issues []proxy_import_issue) {
	seen := make(map[string]bool, len(existing))
	for _, entry := range existing {
		if address, message := normalize_import_proxy(strings.TrimSpace(entry)); message == "" {
			seen[address] = true
		}
	}
	line := 0
	for _, block := range raw {
		block = strings.ReplaceAll(strings.ReplaceAll(block, "\r\n", "\n"), "\r", "\n")
		for _, row := range strings.Split(block, "\n") {
			line++
			for _, entry := range strings.Split(row, ",") {
				entry = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(entry), "\ufeff"))
				if entry == "" {
					continue
				}
				address, message := normalize_import_proxy(entry)
				switch {
				case message != "":
					issues = append(issues, proxy_import_issue{Line: line, Message: message})
				case seen[address]:
					duplicates++
				case outbound.ValidateProxyURL(address) != nil:
					issues = append(issues, proxy_import_issue{Line: line, Message: "代理地址校验失败"})
				default:
					seen[address] = true
					added = append(added, address)
				}
			}
		}
	}
	return
}

func normalize_import_proxy(entry string) (string, string) {
	scheme, authority, explicit := strings.Cut(entry, "://")
	if !explicit {
		scheme, authority = "http", entry
	}
	scheme = strings.ToLower(scheme)
	switch scheme {
	case "http", "https", "socks5":
	default:
		return "", "代理协议仅支持 http、https 和 socks5"
	}
	if explicit {
		authority = strings.TrimSuffix(authority, "/")
	}
	if strings.ContainsAny(authority, "/?#") || strings.IndexFunc(authority, unicode.IsSpace) >= 0 {
		return "", "代理地址不能包含空白、路径、查询参数或片段"
	}
	endpoint := authority
	var user *url.Userinfo
	if credentials, host, ok := strings.Cut(authority, "@"); ok {
		endpoint = host
		name, password, paired := strings.Cut(credentials, ":")
		if !paired || strings.Contains(host, "@") {
			return "", "代理认证格式错误"
		}
		name, name_err := url.PathUnescape(name)
		password, password_err := url.PathUnescape(password)
		if name_err != nil || password_err != nil {
			return "", "代理认证编码错误"
		}
		user = url.UserPassword(name, password)
	} else {
		start := strings.IndexByte(authority, ']') + 1
		parts := strings.SplitN(authority[start:], ":", 4)
		if len(parts) == 4 {
			endpoint = authority[:start] + parts[0] + ":" + parts[1]
			user = url.UserPassword(parts[2], parts[3])
		}
	}
	if user != nil {
		password, _ := user.Password()
		if !valid_import_credential(user.Username()) || !valid_import_credential(password) {
			return "", "代理用户名和密码必须非空且不能包含控制字符"
		}
	}
	host, port, err := net.SplitHostPort(endpoint)
	if err != nil || host == "" || port == "" {
		return "", "请提供主机和端口，IPv6 地址须使用方括号"
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil || number == 0 {
		return "", "代理端口必须为 1 至 65535 的整数"
	}
	if ip, err := netip.ParseAddr(host); err == nil && ip.Zone() == "" && ip.Is6() == strings.HasPrefix(endpoint, "[") {
		host = ip.String()
	} else if strings.HasPrefix(endpoint, "[") || !valid_import_hostname(host) {
		return "", "代理主机名或 IP 地址无效"
	}
	address := url.URL{Scheme: scheme, User: user, Host: net.JoinHostPort(strings.ToLower(host), strconv.FormatUint(number, 10))}
	return address.String(), ""
}

func valid_import_credential(value string) bool {
	return value != "" && utf8.ValidString(value) && strings.IndexFunc(value, unicode.IsControl) < 0
}

func valid_import_hostname(host string) bool {
	if len(host) > 253 || strings.Trim(host, "0123456789.") == "" {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) == 0 || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, c := range label {
			if c != '-' && (c < '0' || c > '9') && (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') {
				return false
			}
		}
	}
	return true
}
