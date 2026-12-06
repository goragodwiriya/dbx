# โปรโตคอล DBX tunnel (v2)

คุยกันระหว่าง DBX (`internal/db/tunnel.go`) กับไฟล์ `tunnel/tunnel.php` บนโฮสต์
ทุกคำขอเป็น HTTPS `POST` ไปที่ URL ของไฟล์ ตัว body เป็นไบนารีที่เข้ารหัสแล้ว

## กุญแจ

- กุญแจคือ 32 ไบต์สุ่ม เก็บเป็น base64 (44 ตัวอักษร)
- ฝั่ง PHP ใช้ค่าที่ฝังในไฟล์หรืออ่าน `DBX_TUNNEL_KEY` จาก environment ของ PHP เมื่อเปิด external key ฝั่ง DBX เก็บใน keyring
- ถ้า `key` ว่างหรือไม่ใช่ 32 ไบต์ tunnel จะถือว่าปิดอยู่

## ซองข้อความ (envelope)

```
body  = "DBX2" | cipher | nonce | ciphertext | tag
AAD   = ("DBX2" + cipher) | (":request" หรือ ":response")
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

DBX เลือก cipher ด้วย `ping` ที่ไม่มีข้อมูลล็อกอิน ลอง `X` ได้ครั้งเดียวถ้า `A` ได้ 404
เมื่อเลือกแล้วจะส่งแต่ละคำสั่งเพียงครั้งเดียวและปฏิเสธ redirect รุ่น 2 ต้องใช้งานกับ PHP รุ่น 2 ทั้งสองฝั่ง

## คำขอ

```json
{ "v": 2, "ts": 1765000000, "id": "9f1c…(24 hex)", "op": "exec", … }
```

| ช่อง | ความหมาย |
|---|---|
| `v` | รุ่นโปรโตคอล (2) |
| `ts` | เวลา unix ของเครื่อง DBX ถ้าต่างจากเซิร์ฟเวอร์เกิน 300 วินาที จะได้รหัส `CLOCK` |
| `id` | รหัสสุ่มของคำขอ ห้ามซ้ำ |
| `op` | `ping`, `exec` หรือ `remove` |

### การกันคำขอซ้ำ (replay)

PHP เก็บรหัสคำขอ 600 วินาทีในไดเรกทอรีส่วนตัวแยกตามกุญแจ ภายใต้ `DBX_REPLAY_DIR` หรือระบบ temp
แต่ละ worker ใช้ lock เดียวกันและแทนที่ไฟล์รายการแบบ atomic เมื่อ lock หรือบันทึกไม่ได้จะตอบ `REPLAY_STORE` และหยุดก่อนทำงาน
การติดตั้งหลายโหนดต้องใช้พื้นที่ร่วมที่รองรับ lock และ atomic rename หรือออกกุญแจและ URL แยกตามโหนด

## คำตอบ

```json
{ "ok": true, "id": "…", "op": "exec", … }
{ "ok": false, "id": "…", "op": "exec", "code": "READONLY", "error": "refused: DELETE FROM …" }
```

DBX ตรวจ id, op และ cipher ให้ตรงกับคำขอก่อนรับผล ข้อผิดพลาดจะส่งกลับไปแบบเข้ารหัสได้ ก็ต่อเมื่อคำขอยืนยันตัวตนผ่านแล้วเท่านั้น

| code | ความหมาย |
|---|---|
| `CLOCK` | นาฬิกาต่างกันเกิน 5 นาที (`error` บอกเวลาของเซิร์ฟเวอร์) |
| `REPLAY` | ไม่มี `id` หรือ `id` ถูกใช้ไปแล้ว |
| `OP` | ไม่รู้จัก `op` |
| `READONLY` | tunnel ตั้งเป็นอ่านอย่างเดียว แต่คำขอมีคำสั่งเขียน |
| `NOCONN` | ไม่ได้ส่ง `conn` มา และไม่ได้เปิด `site_config` (หรือหาไฟล์ค่าของเว็บไม่เจอ) |
| `DRIVER` | โฮสต์ไม่มี PDO หรือไม่มีไดรเวอร์ที่ขอ |
| `REPLAY_STORE` | บันทึก request ID ไม่ได้ |
| `TARGET` | ปลายทางขัดกับค่าที่กำหนดบนโฮสต์ |
| `LIMIT` | ขนาดข้อมูลหรือเวลาทำงานเกินเพดาน |
| `REMOVE` | ลบไฟล์บนโฮสต์ไม่ได้ |
| `ERROR` | ข้อผิดพลาดอื่น เช่น เชื่อมต่อฐานข้อมูลไม่ได้ |

ซองคำขอ คำตอบ และข้อมูลหลังคลาย zlib มีเพดาน 16 MiB ส่งได้สูงสุด 1,000 statements ต่อคำขอ

## ค่าเชื่อมต่อฐานข้อมูล (`conn`)

```json
{ "driver": "mysql|pgsql|sqlite", "host": "localhost", "port": 3306,
  "user": "…", "pass": "…", "dbname": "…", "path": "data/app.sqlite" }
```

- `driver` เป็นชื่อไดรเวอร์ PDO: `mysql`, `pgsql`, `sqlite` หรือ `sqlsrv` (SQL Server ผ่าน pdo_sqlsrv: เข้ารหัสการเชื่อมต่อโดยยอมรับใบรับรองที่ลงนามเอง และใส่ `host\INSTANCE` สำหรับ named instance ได้)
- โหมดปกติผูก driver, host, port, user, dbname หรือพาธ SQLite ไว้ใน PHP รหัสผ่านฐานข้อมูลมากับคำขอที่เข้ารหัส
- โหมด `-client-target` อนุญาตให้ผู้ถือกุญแจเลือกปลายทาง ใช้เมื่อจำเป็นต้องจัดการหลายฐาน
- เมื่อเปิด `site_config` เซิร์ฟเวอร์ปฏิเสธการส่ง `conn` ทับค่าของเว็บ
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
{ "ok": true, "version": 2, "php": "8.3.6", "sapi": "fpm-fcgi", "server": "nginx", "os": "Linux",
  "drivers": ["mysql", "sqlite"], "ext": { "openssl": true, "sodium": true, "zlib": true },
  "limits": { "memory_limit": "256M", "max_execution_time": "30", "post_max_size": "8M", "upload_max_filesize": "2M" },
  "readonly": false, "siteConfig": true,
  "site": { "source": "Kotchasan settings/database.php", "driver": "mysql", "host": "localhost", "dbname": "shop", "prefix": "app" },
  "serverVersion": "10.11.6-MariaDB", "connectError": "", "time": 1765000000 }
```

- `site` มีเมื่อเปิด `site_config` และหาไฟล์ค่าเจอเท่านั้น และจะไม่ส่งรหัสผ่านกลับมา
- ผลตอบกลับมี `targetMode`, `target`, `clientIP`, `expires` และ `replayReady` สำหรับแสดงนโยบายที่โฮสต์ใช้งานจริง
- `serverVersion` และ `connectError` มีเมื่อขอ `connect`

## `op: "exec"`

```json
{ "op": "exec", "conn": {…}, "db": "shop",
  "stmts": [ { "sql": "SELECT * FROM items WHERE id = ?", "params": [5], "rows": true } ],
  "tx": false, "limit": 1000, "maxBytes": 8388608, "stopOnError": false, "requireRow": false }
```

| ช่อง | ความหมาย |
|---|---|
| `stmts[].sql` | ส่งหนึ่งคำสั่งต่อสมาชิกของ batch |
| `stmts[].params` | ค่าสำหรับ `?` ตามลำดับ: `null`, string, bool หรือ `{"b": base64}` สำหรับข้อมูลไบนารี |
| `stmts[].rows` | คาดว่าคำสั่งคืนแถว (ใช้ `query` แทน `exec`) |
| `tx` | รันทุกคำสั่งใน transaction เดียว ถ้ามีคำสั่งพังจะ rollback และหยุดทันที |
| `limit` | จำนวนแถวสูงสุดต่อผลลัพธ์ สูงสุด 10,000 แถว |
| `maxBytes` | งบขนาดข้อมูลรวมของคำตอบ สูงสุด 8 MiB ต่อชุดข้อมูล |
| `stopOnError` | หยุดที่คำสั่งแรกที่พัง |
| `requireRow` | ถือว่าพัง (`error: "NOROW"`) ถ้าคำสั่งไม่คืนแถวและไม่กระทบแถวใดเลย ใช้ตรวจการบันทึกข้อมูลที่แถวถูกคนอื่นแก้ไปแล้ว |
| `fullBinary` | (ไม่บังคับ) ส่งข้อมูลไบนารีที่ใหญ่เกิน 1 MiB มาครบ ใช้ตอนสำรองและโอนข้อมูล ไม่ใช้กับหน้าจอ |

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
  - ถ้าใหญ่เกิน 1 MiB และไม่ได้ขอ fullBinary จะส่ง `b` เป็นค่าว่าง แต่ยังบอก `n`

ฟิลด์อื่นของแต่ละผลลัพธ์:

- `more` — ยังมีแถวเหลือที่ไม่ได้ส่งมา (ติด `limit` หรือ `maxBytes`)
- `sets` — (SQL Server) ผลลัพธ์ชุดถัดไปของ batch เดียวกัน แต่ละชุดมี `columns`, `rows`, `more` เหมือนผลหลัก ชุดที่ไม่มีคอลัมน์ (จาก `SET`, `INSERT` ฯลฯ) จะถูกข้าม
- DBX เขียนค่า NULL ของคำสั่ง SQL Server เป็นคำว่า `NULL` ในตัวคำสั่งแทนการส่งเป็น `?` เพราะ NULL ที่ผูกเป็นข้อความแปลงเป็น varbinary ไม่ได้
- `insertId` — ไม่ส่งสำหรับ PostgreSQL ให้ใช้ `RETURNING` แทน

### tunnel แบบอ่านอย่างเดียว

เมื่อตั้ง `readonly => true` tunnel ป้องกันการเขียนสองชั้น:

1. ตรวจคำแรกของทุกคำสั่งก่อนรัน คำสั่งที่ผ่านได้:
   - `SELECT` (ยกเว้นที่มี `INTO`)
   - `SHOW`, `DESCRIBE`, `EXPLAIN`, `WITH`, `VALUES`, `TABLE`, `USE`
   - `PRAGMA` ที่ไม่มี `=`
2. MySQL และ PostgreSQL รันทุกคำสั่งใน transaction แบบ `READ ONLY` แล้ว rollback ตอนจบเสมอ
3. SQLite เปิดไฟล์ด้วย OPEN_READONLY และเปิด query_only ตัวไดรเวอร์ตรวจพาธไฟล์แนบด้วย open_basedir ที่จำกัดเฉพาะไฟล์ฐานข้อมูล

## `op: "remove"`

tunnel ลบไฟล์ตัวเอง (`unlink(__FILE__)`) แล้วตอบ `{ "ok": true, "removed": true, "id": "…", "op": "remove" }`

เมื่อลบไม่สำเร็จจะตอบข้อผิดพลาด REMOVE แอปจะแจ้งผลสำเร็จต่อเมื่อได้รับการยืนยันการลบ

## การยกเลิกคำสั่ง

- โปรโตคอลไม่มีคำสั่งยกเลิก ปุ่มหยุดใน DBX ตัดการเชื่อมต่อ HTTP ของคำขอนั้นแทน
- PHP รู้ว่าผู้เรียกหายไปก็ตอนส่งคำตอบเท่านั้น คำสั่ง SQL ที่กำลังรันอยู่จึงทำงานต่อจนจบ
  - คำสั่งที่รันใน `tx` จะยัง commit ตามปกติ
