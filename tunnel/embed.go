// Package tunnel carries tunnel.php and fills in its settings.
package tunnel

import (
	_ "embed"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

//go:embed tunnel.php
var template string

// Options are the settings written into a generated tunnel.php.
type Options struct {
	Key        string   `json:"key"`
	ReadOnly   bool     `json:"readOnly"`
	SiteConfig bool     `json:"siteConfig"`
	AllowIPs   []string `json:"allowIps"`
	ExpireDays int      `json:"expireDays"` // 0 = never
}

var (
	reKey     = regexp.MustCompile(`('key'\s*=>\s*)'[^']*'`)
	reRO      = regexp.MustCompile(`('readonly'\s*=>\s*)(true|false)`)
	reSite    = regexp.MustCompile(`('site_config'\s*=>\s*)(true|false)`)
	reIPs     = regexp.MustCompile(`('allow_ips'\s*=>\s*)array\([^)]*\)`)
	reExpires = regexp.MustCompile(`('expires'\s*=>\s*)\d+`)
)

// Build returns tunnel.php with the options filled in.
func Build(o Options) (string, error) {
	if len(o.Key) != 44 || strings.ContainsAny(o.Key, "'\\") {
		return "", fmt.Errorf("กุญแจไม่ถูกต้อง")
	}
	var ips []string
	for _, ip := range o.AllowIPs {
		ip = strings.TrimSpace(ip)
		if ip == "" {
			continue
		}
		if _, _, err := net.ParseCIDR(ip); err != nil && net.ParseIP(ip) == nil {
			return "", fmt.Errorf("IP %q ไม่ถูกต้อง (ใส่ได้ทั้ง 203.0.113.5 และ 198.51.100.0/24)", ip)
		}
		ips = append(ips, "'"+ip+"'")
	}
	var exp int64
	if o.ExpireDays > 0 {
		exp = time.Now().Add(time.Duration(o.ExpireDays) * 24 * time.Hour).Unix()
	}
	s := template
	s = reKey.ReplaceAllString(s, "${1}'"+o.Key+"'")
	s = reRO.ReplaceAllString(s, "${1}"+strconv.FormatBool(o.ReadOnly))
	s = reSite.ReplaceAllString(s, "${1}"+strconv.FormatBool(o.SiteConfig))
	s = reIPs.ReplaceAllString(s, "${1}array("+strings.Join(ips, ", ")+")")
	s = reExpires.ReplaceAllString(s, "${1}"+strconv.FormatInt(exp, 10))
	return s, nil
}
