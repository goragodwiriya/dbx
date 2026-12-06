# โปรโตคอล DBX tunnel (v1)

คุยกันระหว่าง DBX (`internal/db/tunnel.go`) กับไฟล์ `tunnel/tunnel.php` บนโฮสต์
ทุกคำขอเป็น HTTP `POST` ไปที่ URL ของไฟล์ ตัว body เป็นไบนารีที่เข้ารหัสแล้ว

## กุญแจ

- กุญแจคือ 32 ไบต์สุ่ม เก็บเป็น base64 (44 ตัวอักษร)
- ฝั่ง PHP เก็บไว้ใน `$DBX_CONFIG['key']` ฝั่ง DBX เก็บใน keyring
- ถ้า `key` ว่างหรือไม่ใช่ 32 ไบต์ tunnel จะถือว่าปิดอยู่

## ซองข้อความ (envelope)

```
body  = "DBX1" | cipher | nonce | ciphertext | tag
AAD   = 5 ไบต์แรก ("DBX1" + cipher)
```

| cipher | อัลกอริทึม | nonce | tag |
|---|---|---|---|
| `A` | AES-256-GCM (ต้องมี openssl) | 12 ไบต์ | 16 ไบต์ |
| `X` | XChaCha20-Poly1305 (ต้องมี sodium) | 24 ไบต์ | 16 ไบต์ |

- nonce สุ่มใหม่ทุกข้อความ
- เซิร์ฟเวอร์ตอบด้วย cipher เดียวกับที่คำขอใช้

ข้อความก่อนเข้ารหัส (plain) มีไบต์แรกบอกรูปแบบ:

- `J` + JSON
- `Z` + zlib(JSON) — ในฝั่ง PHP คือ `gzcompress`, ใช้เมื่อ JSON ยาวตั้งแต่ราว 1 KB

## การปิดบังตัว

tunnel ตอบ `404 Not Found` ด้วยหน้า HTML แบบเดียวกับ Apache ในกรณีเหล่านี้:

- ไม่ใช่ `POST`
- ยังไม่ได้ตั้งกุญแจ
- เลยเวลา `expires`
- IP ผู้เรียกไม่อยู่ใน `allow_ips` (รับทั้ง IP เดี่ยวและช่วง CIDR, IPv4 และ IPv6)
- ถอดรหัสหรือตรวจ tag ไม่ผ่าน
- JSON ไม่ถูกต้อง

คนที่ไม่มีกุญแจจึงแยกไม่ออกว่าไฟล์นี้มีอยู่จริง

ฝั่ง DBX: ถ้าส่งด้วย `A` แล้วได้ 404 จะลองส่งใหม่ด้วย `X` หนึ่งครั้ง (เผื่อโฮสต์ไม่มี openssl)
ถ้าใช้ `X` ได้ จะใช้ `X` ต่อไปตลอดการเชื่อมต่อนั้น

## คำขอ

```json
{ "v": 1, "ts": 1765000000, "id": "9f1c…(24 hex)", "op": "exec", … }
```

| ช่อง | ความหมาย |
|---|---|
| `v` | รุ่นโปรโตคอล (1) |
| `ts` | เวลา unix ของเครื่อง DBX ถ้าต่างจากเซิร์ฟเวอร์เกิน 300 วินาที จะได้รหัส `CLOCK` |
| `id` | รหัสสุ่มของคำขอ ห้ามซ้ำ |
| `op` | `ping`, `exec` หรือ `remove` |

### การกันคำขอซ้ำ (replay)

- tunnel จด `id` ที่เคยเห็นไว้ในไฟล์ `dbx_<sha256(key)[:16]>.ids`
  - ไฟล์อยู่ในโฟลเดอร์ temp ของระบบ หรือ `session.save_path`
  - เก็บไว้ 600 วินาที
- คำขอที่ใช้ `id` ซ้ำจะได้รหัส `REPLAY`
- ถ้าโฮสต์ไม่มีโฟลเดอร์ที่เขียนได้ จะเหลือแค่การตรวจเวลา 5 นาที

## คำตอบ

```json
{ "ok": true, … }
{ "ok": false, "code": "READONLY", "error": "refused: DELETE FROM …" }
```

ข้อผิดพลาดจะส่งกลับไปแบบเข้ารหัสได้ ก็ต่อเมื่อคำขอยืนยันตัวตนผ่านแล้วเท่านั้น

| code | ความหมาย |
|---|---|
| `CLOCK` | นาฬิกาต่างกันเกิน 5 นาที (`error` บอกเวลาของเซิร์ฟเวอร์) |
| `REPLAY` | ไม่มี `id` หรือ `id` ถูกใช้ไปแล้ว |
| `OP` | ไม่รู้จัก `op` |
| `READONLY` | tunnel ตั้งเป็นอ่านอย่างเดียว แต่คำขอมีคำสั่งเขียน |
| `NOCONN` | ไม่ได้ส่ง `conn` มา และไม่ได้เปิด `site_config` (หรือหาไฟล์ค่าของเว็บไม่เจอ) |
| `DRIVER` | โฮสต์ไม่มี PDO หรือไม่มีไดรเวอร์ที่ขอ |
| `JSON` | เข้ารหัสคำตอบเป็น JSON ไม่ได้ |
| `ERROR` | ข้อผิดพลาดอื่น เช่น เชื่อมต่อฐานข้อมูลไม่ได้ |

## ค่าเชื่อมต่อฐานข้อมูล (`conn`)

```json
{ "driver": "mysql|pgsql|sqlite", "host": "localhost", "port": 3306,
  "user": "…", "pass": "…", "dbname": "…", "path": "data/app.sqlite" }
```

- ถ้าไม่ส่ง `conn` และเปิด `site_config` ไว้ tunnel จะอ่านค่าจากไฟล์ของเว็บแทน
  - ไฟล์ที่อ่าน: `settings/database.php` (Kotchasan), `wp-config.php` (WordPress) หรือ `.env` (Laravel)
  - ค้นในโฟลเดอร์ของ tunnel และโฟลเดอร์แม่อีกสองชั้น
- `db` (ระดับบนสุดของคำขอ) คือฐานข้อมูลที่จะใช้
  - MySQL: สั่ง `USE`
  - PostgreSQL: ใส่ใน DSN
- SQLite ที่ระบุ path แบบสัมพัทธ์ จะนับจากโฟลเดอร์ของ tunnel

## `op: "ping"`

| คำขอ | ความหมาย |
|---|---|
| `connect` | ถ้าเป็น `true` จะลองต่อฐานข้อมูลด้วย |
| `conn`, `db` | ไม่บังคับ |

คำตอบ:

```json
{ "ok": true, "version": 1, "php": "8.3.6", "sapi": "fpm-fcgi", "server": "nginx", "os": "Linux",
  "drivers": ["mysql", "sqlite"], "ext": { "openssl": true, "sodium": true, "zlib": true },
  "limits": { "memory_limit": "256M", "max_execution_time": "30", "post_max_size": "8M", "upload_max_filesize": "2M" },
  "readonly": false, "siteConfig": true,
  "site": { "source": "Kotchasan settings/database.php", "driver": "mysql", "host": "localhost", "dbname": "shop", "prefix": "app" },
  "serverVersion": "10.11.6-MariaDB", "connectError": "", "time": 1765000000 }
```

- `site` มีเมื่อเปิด `site_config` และหาไฟล์ค่าเจอเท่านั้น และจะไม่ส่งรหัสผ่านกลับมา
- `serverVersion` และ `connectError` มีเมื่อขอ `connect`

## `op: "exec"`

```json
{ "op": "exec", "conn": {…}, "db": "shop",
  "stmts": [ { "sql": "SELECT * FROM items WHERE id = ?", "params": [5], "rows": true } ],
  "tx": false, "limit": 1000, "maxBytes": 8388608, "stopOnError": false, "requireRow": false }
```

| ช่อง | ความหมาย |
|---|---|
| `stmts[].sql` | คำสั่ง SQL หนึ่งคำสั่ง ไม่รองรับหลายคำสั่งในก้อนเดียว (ปิด MULTI_STATEMENTS ไว้) |
| `stmts[].params` | ค่าสำหรับ `?` ตามลำดับ: `null`, string, bool หรือ `{"b": base64}` สำหรับข้อมูลไบนารี |
| `stmts[].rows` | คาดว่าคำสั่งคืนแถว (ใช้ `query` แทน `exec`) |
| `tx` | รันทุกคำสั่งใน transaction เดียว ถ้ามีคำสั่งพังจะ rollback และหยุดทันที |
| `limit` | จำนวนแถวสูงสุดต่อผลลัพธ์ (`-1` = ไม่จำกัด) |
| `maxBytes` | งบขนาดข้อมูลรวมของคำตอบ หมดงบเมื่อไรก็หยุดดึงแถว |
| `stopOnError` | หยุดที่คำสั่งแรกที่พัง |
| `requireRow` | ถือว่าพัง (`error: "NOROW"`) ถ้าคำสั่งไม่คืนแถวและไม่กระทบแถวใดเลย ใช้ตรวจการบันทึกข้อมูลที่แถวถูกคนอื่นแก้ไปแล้ว |

คำตอบ:

```json
{ "ok": true, "results": [
  { "sql": "…", "hasRows": true, "columns": [ { "name": "id", "type": "LONG" } ],
    "rows": [ [ "5", "ปากกา", null, { "b": "iVBORw0…", "n": 1832 } ] ],
    "more": false, "affected": 0, "insertId": 0, "ms": 0.412 },
  { "sql": "…", "hasRows": false, "affected": 0, "insertId": 0, "error": "Error 1146 Table 'shop.nope' doesn't exist", "ms": 0.2 }
] }
```

ค่าในแต่ละช่องของแถว:

- `null`
- string — ตัวเลขก็ส่งเป็น string
- `{"b": base64, "n": ขนาด}` — ข้อมูลที่ไม่ใช่ UTF-8 หรือมีไบต์ `\0`
  - ถ้าใหญ่เกิน 1 MiB จะส่ง `b` เป็นค่าว่าง แต่ยังบอก `n`

ฟิลด์อื่นของแต่ละผลลัพธ์:

- `more` — ยังมีแถวเหลือที่ไม่ได้ส่งมา (ติด `limit` หรือ `maxBytes`)
- `insertId` — ไม่ส่งสำหรับ PostgreSQL ให้ใช้ `RETURNING` แทน

### tunnel แบบอ่านอย่างเดียว

เมื่อตั้ง `readonly => true` tunnel ป้องกันการเขียนสองชั้น:

1. ตรวจคำแรกของทุกคำสั่งก่อนรัน คำสั่งที่ผ่านได้:
   - `SELECT` (ยกเว้นที่มี `INTO`)
   - `SHOW`, `DESCRIBE`, `EXPLAIN`, `WITH`, `VALUES`, `TABLE`, `USE`
   - `PRAGMA` ที่ไม่มี `=`
2. MySQL และ PostgreSQL รันทุกคำสั่งใน transaction แบบ `READ ONLY` แล้ว rollback ตอนจบเสมอ

## `op: "remove"`

tunnel ลบไฟล์ตัวเอง (`unlink(__FILE__)`) แล้วตอบ `{ "ok": true, "removed": true|false }`

## การยกเลิกคำสั่ง

- โปรโตคอลไม่มีคำสั่งยกเลิก ปุ่มหยุดใน DBX ตัดการเชื่อมต่อ HTTP ของคำขอนั้นแทน
- PHP รู้ว่าผู้เรียกหายไปก็ตอนส่งคำตอบเท่านั้น คำสั่ง SQL ที่กำลังรันอยู่จึงทำงานต่อจนจบ
  - คำสั่งที่รันใน `tx` จะยัง commit ตามปกติ
