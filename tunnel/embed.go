// Package tunnel carries tunnel.php and fills in its settings.
package tunnel

import (
	_ "embed"
	"encoding/base64"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

//go:embed tunnel.php
var template string

type Target struct {
	Driver   string `json:"driver"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	User     string `json:"user"`
	Database string `json:"dbname"`
	Path     string `json:"path"`
}

type Options struct {
	Key          string   `json:"key"`
	ExternalKey  bool     `json:"externalKey"`
	Writable     bool     `json:"writable"`
	SiteConfig   bool     `json:"siteConfig"`
	ClientTarget bool     `json:"clientTarget"` // explicitly allow the client to select the target
	Target       Target   `json:"target"`
	AllowIPs     []string `json:"allowIps"`
	ExpireDays   int      `json:"expireDays"`
	NoExpiry     bool     `json:"noExpiry"` // the file works until it is deleted or the key changes
}

func phpString(s string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, "'", `\'`).Replace(s) + "'"
}

func Build(o Options) (string, error) {
	key, err := base64.StdEncoding.Strict().DecodeString(o.Key)
	if (!o.ExternalKey || o.Key != "") && (err != nil || len(key) != 32 || base64.StdEncoding.EncodeToString(key) != o.Key) {
		return "", fmt.Errorf("กุญแจต้องเป็น base64 ของข้อมูล 32 ไบต์")
	}
	if o.ExternalKey {
		o.Key = ""
	}
	days := o.ExpireDays
	if days == 0 {
		days = 1
	}
	if days < 1 || days > 90 {
		return "", fmt.Errorf("อายุ tunnel ต้องอยู่ระหว่าง 1 ถึง 90 วัน")
	}
	if o.SiteConfig && o.ClientTarget {
		return "", fmt.Errorf("เลือกปลายทางได้เพียงโหมดเดียว")
	}
	target := "array()"
	if !o.SiteConfig && !o.ClientTarget {
		t := o.Target
		switch t.Driver {
		case "sqlite":
			if strings.TrimSpace(t.Path) == "" || strings.ContainsRune(t.Path, 0) {
				return "", fmt.Errorf("ระบุไฟล์ SQLite บนเซิร์ฟเวอร์ก่อนสร้าง tunnel")
			}
			target = "array('driver' => 'sqlite', 'path' => " + phpString(t.Path) + ")"
		case "mysql", "pgsql", "sqlsrv":
			if t.Host == "" {
				t.Host = "localhost"
			}
			if t.Port == 0 {
				t.Port = map[string]int{"mysql": 3306, "pgsql": 5432, "sqlsrv": 1433}[t.Driver]
			}
			// An empty Database leaves the tunnel open to every database the user can reach.
			if t.Port < 1 || t.Port > 65535 || t.User == "" || strings.ContainsAny(t.Database+t.Host, ";\x00\r\n") {
				return "", fmt.Errorf("ระบุ host, port และผู้ใช้ฐานข้อมูลปลายทางให้ครบและถูกต้อง")
			}
			target = fmt.Sprintf("array('driver' => %s, 'host' => %s, 'port' => %d, 'user' => %s, 'dbname' => %s)", phpString(t.Driver), phpString(t.Host), t.Port, phpString(t.User), phpString(t.Database))
		default:
			return "", fmt.Errorf("เลือกฐานข้อมูลปลายทางก่อนสร้าง tunnel")
		}
	}
	var ips []string
	for _, ip := range o.AllowIPs {
		ip = strings.TrimSpace(ip)
		if ip == "" {
			continue
		}
		if _, _, err := net.ParseCIDR(ip); err != nil && net.ParseIP(ip) == nil {
			return "", fmt.Errorf("IP %q ไม่ถูกต้อง", ip)
		}
		ips = append(ips, phpString(ip))
	}
	expires := time.Now().AddDate(0, 0, days).Unix()
	if o.NoExpiry {
		expires = -1
	}
	return strings.NewReplacer(
		"/* DBX_KEY */ ''", phpString(o.Key),
		"/* DBX_EXTERNAL */ false", strconv.FormatBool(o.ExternalKey),
		"/* DBX_READONLY */ true", strconv.FormatBool(!o.Writable),
		"/* DBX_SITE */ false", strconv.FormatBool(o.SiteConfig),
		"/* DBX_CLIENT */ false", strconv.FormatBool(o.ClientTarget),
		"/* DBX_TARGET */ array()", target,
		"/* DBX_IPS */ array()", "array("+strings.Join(ips, ", ")+")",
		"/* DBX_EXPIRES */ 0", strconv.FormatInt(expires, 10),
	).Replace(template), nil
}

// CheckPrivate verifies the mode before any embedded key is written. Some
// mounted filesystems silently ignore the mode requested by CreateTemp.
func CheckPrivate(f *os.File) error {
	// Windows uses the directory ACL.
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() && info.Mode().Perm()&0077 != 0 {
		return fmt.Errorf("ปลายทางไม่รองรับสิทธิ์ไฟล์ส่วนตัว กรุณาเลือกโฟลเดอร์ส่วนตัวหรือใช้ DBX_TUNNEL_KEY บนเซิร์ฟเวอร์")
	}
	return nil
}

// Save replaces even an existing public file with a private file, atomically.
func Save(path, php string, externalKey bool) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".dbx-tunnel-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if !externalKey {
		if err := CheckPrivate(f); err != nil {
			f.Close()
			return err
		}
	}
	if _, err := f.WriteString(php); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
