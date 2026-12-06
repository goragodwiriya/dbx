-- Demo store used for the website screenshots (scripts/screenshots.mjs).
-- Everything here is made up.
PRAGMA foreign_keys = ON;

CREATE TABLE categories (
  id    INTEGER PRIMARY KEY,
  name  TEXT NOT NULL,
  slug  TEXT NOT NULL UNIQUE
);

CREATE TABLE products (
  id          INTEGER PRIMARY KEY,
  category_id INTEGER NOT NULL REFERENCES categories(id),
  sku         TEXT NOT NULL UNIQUE,
  name        TEXT NOT NULL,
  price       NUMERIC(10,2) NOT NULL,
  stock       INTEGER NOT NULL DEFAULT 0,
  active      INTEGER NOT NULL DEFAULT 1,
  created_at  TEXT NOT NULL
);
CREATE INDEX idx_products_category ON products(category_id);

CREATE TABLE customers (
  id          INTEGER PRIMARY KEY,
  first_name  TEXT NOT NULL,
  last_name   TEXT NOT NULL,
  email       TEXT NOT NULL UNIQUE,
  phone       TEXT,
  province    TEXT,
  created_at  TEXT NOT NULL
);

CREATE TABLE orders (
  id          INTEGER PRIMARY KEY,
  customer_id INTEGER NOT NULL REFERENCES customers(id),
  order_date  TEXT NOT NULL,
  status      TEXT NOT NULL CHECK (status IN ('pending','paid','shipped','cancelled')),
  total       NUMERIC(12,2) NOT NULL DEFAULT 0
);
CREATE INDEX idx_orders_customer ON orders(customer_id);

CREATE TABLE order_items (
  id          INTEGER PRIMARY KEY,
  order_id    INTEGER NOT NULL REFERENCES orders(id) ON DELETE CASCADE,
  product_id  INTEGER NOT NULL REFERENCES products(id),
  qty         INTEGER NOT NULL,
  unit_price  NUMERIC(10,2) NOT NULL
);
CREATE INDEX idx_items_order ON order_items(order_id);

CREATE TABLE payments (
  id         INTEGER PRIMARY KEY,
  order_id   INTEGER NOT NULL REFERENCES orders(id),
  method     TEXT NOT NULL,
  amount     NUMERIC(12,2) NOT NULL,
  paid_at    TEXT NOT NULL
);

INSERT INTO categories (id, name, slug) VALUES
 (1, 'กาแฟ', 'coffee'), (2, 'ชา', 'tea'), (3, 'เบเกอรี่', 'bakery'),
 (4, 'อุปกรณ์ชงกาแฟ', 'equipment'), (5, 'ของที่ระลึก', 'gifts');

INSERT INTO products (id, category_id, sku, name, price, stock, active, created_at) VALUES
 (1, 1, 'CF-001', 'เมล็ดกาแฟอาราบิก้า คั่วกลาง 250 ก.', 320.00, 48, 1, '2026-01-05 09:12:00'),
 (2, 1, 'CF-002', 'เมล็ดกาแฟอาราบิก้า คั่วเข้ม 250 ก.', 320.00, 35, 1, '2026-01-05 09:14:00'),
 (3, 1, 'CF-003', 'กาแฟดริปซอง 10 ซอง', 189.00, 120, 1, '2026-01-12 10:02:00'),
 (4, 1, 'CF-004', 'โคลด์บรูว์ขวด 500 มล.', 145.00, 60, 1, '2026-02-01 08:30:00'),
 (5, 1, 'CF-005', 'เมล็ดกาแฟโรบัสต้า 500 ก.', 280.00, 22, 1, '2026-02-03 14:45:00'),
 (6, 1, 'CF-006', 'กาแฟสกัดเย็นเข้มข้น', 210.00, 0, 0, '2026-02-10 11:20:00'),
 (7, 2, 'TE-001', 'ชาอู่หลงก้านอ่อน 100 ก.', 250.00, 40, 1, '2026-01-07 09:00:00'),
 (8, 2, 'TE-002', 'ชาเขียวมัทฉะ 50 ก.', 390.00, 18, 1, '2026-01-07 09:05:00'),
 (9, 2, 'TE-003', 'ชาไทยสูตรโบราณ 200 ก.', 120.00, 75, 1, '2026-01-20 16:40:00'),
 (10, 2, 'TE-004', 'ชาดอกอัญชัน 30 ก.', 95.00, 64, 1, '2026-03-02 13:10:00'),
 (11, 3, 'BK-001', 'ครัวซองต์เนยสด', 65.00, 30, 1, '2026-01-09 06:30:00'),
 (12, 3, 'BK-002', 'บราวนี่ช็อกโกแลต', 75.00, 25, 1, '2026-01-09 06:35:00'),
 (13, 3, 'BK-003', 'ขนมปังโฮลวีต', 89.00, 14, 1, '2026-01-15 06:20:00'),
 (14, 3, 'BK-004', 'ชีสเค้กหน้าไหม้', 125.00, 12, 1, '2026-02-14 07:00:00'),
 (15, 4, 'EQ-001', 'ดริปเปอร์เซรามิก', 450.00, 15, 1, '2026-01-25 10:00:00'),
 (16, 4, 'EQ-002', 'กาน้ำคอห่าน 600 มล.', 890.00, 9, 1, '2026-01-25 10:05:00'),
 (17, 4, 'EQ-003', 'เครื่องบดกาแฟมือหมุน', 1290.00, 7, 1, '2026-02-18 15:30:00'),
 (18, 4, 'EQ-004', 'กระดาษกรอง 100 แผ่น', 120.00, 200, 1, '2026-02-18 15:35:00'),
 (19, 4, 'EQ-005', 'ตาชั่งดิจิทัลจับเวลา', 690.00, 11, 1, '2026-03-05 12:00:00'),
 (20, 5, 'GF-001', 'แก้วเซรามิกลายช้าง', 280.00, 33, 1, '2026-01-30 11:00:00'),
 (21, 5, 'GF-002', 'ถุงผ้าแคนวาส', 190.00, 50, 1, '2026-01-30 11:05:00'),
 (22, 5, 'GF-003', 'ชุดของขวัญกาแฟ 3 รสชาติ', 750.00, 20, 1, '2026-03-10 09:30:00'),
 (23, 5, 'GF-004', 'แก้วเก็บความเย็น 20 ออนซ์', 450.00, 26, 1, '2026-03-12 10:15:00'),
 (24, 5, 'GF-005', 'โปสการ์ดชุดดอยสูง', 60.00, 140, 1, '2026-03-15 14:00:00');

CREATE TABLE _first (i INTEGER PRIMARY KEY, v TEXT);
CREATE TABLE _last (i INTEGER PRIMARY KEY, v TEXT);
CREATE TABLE _prov (i INTEGER PRIMARY KEY, v TEXT);
INSERT INTO _first (v) VALUES ('สมชาย'),('สุดารัตน์'),('ปิยะ'),('อรุณี'),('ธนากร'),('กมลชนก'),('วิชัย'),('ณัฐธิดา'),('ประเสริฐ'),('พิมพ์ชนก'),('อนุชา'),('จิราพร'),('ศักดิ์ชัย'),('มาลัย'),('เกียรติศักดิ์'),('รัตนา');
INSERT INTO _last (v) VALUES ('ใจดี'),('ศรีสุข'),('มั่นคง'),('ทองดี'),('บุญมา'),('แก้วใส'),('สายทอง'),('พงษ์ไพบูลย์'),('รุ่งเรือง'),('วงศ์สวัสดิ์'),('ชัยมงคล');
INSERT INTO _prov (v) VALUES ('กรุงเทพมหานคร'),('เชียงใหม่'),('ขอนแก่น'),('ภูเก็ต'),('ชลบุรี'),('นครราชสีมา'),('สงขลา'),('เชียงราย'),('นนทบุรี');

WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM n WHERE x < 60)
INSERT INTO customers (id, first_name, last_name, email, phone, province, created_at)
SELECT x,
  (SELECT v FROM _first WHERE i = (x * 7) % 16 + 1),
  (SELECT v FROM _last WHERE i = (x * 5) % 11 + 1),
  'customer' || printf('%03d', x) || '@example.com',
  CASE WHEN x % 6 = 0 THEN NULL ELSE '08' || printf('%d-%03d-%04d', x % 10, (x * 37) % 1000, (x * 7919) % 10000) END,
  (SELECT v FROM _prov WHERE i = (x * 3) % 9 + 1),
  datetime('2026-01-01', '+' || (x * 2) || ' days', '+' || (x * 37 % 600) || ' minutes')
FROM n;

WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM n WHERE x < 240)
INSERT INTO orders (id, customer_id, order_date, status)
SELECT x, (x * 13) % 60 + 1,
  datetime('2026-02-01', '+' || (x * 23 / 24) || ' days', '+' || (x * 53 % 720) || ' minutes'),
  CASE WHEN x > 228 THEN 'pending' WHEN x % 17 = 0 THEN 'cancelled' WHEN x > 200 THEN 'paid' ELSE 'shipped' END
FROM n;

WITH RECURSIVE n(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM n WHERE x < 600)
INSERT INTO order_items (id, order_id, product_id, qty, unit_price)
SELECT x, (x - 1) * 2 / 5 + 1, (x * 11) % 24 + 1, (x * 7) % 3 + 1,
  (SELECT price FROM products WHERE id = (x * 11) % 24 + 1)
FROM n;

UPDATE orders SET total = (SELECT COALESCE(SUM(qty * unit_price), 0) FROM order_items WHERE order_id = orders.id);

INSERT INTO payments (order_id, method, amount, paid_at)
SELECT id, CASE id % 3 WHEN 0 THEN 'PromptPay' WHEN 1 THEN 'บัตรเครดิต' ELSE 'โอนผ่านธนาคาร' END, total,
  datetime(order_date, '+' || (id % 50) || ' minutes')
FROM orders WHERE status IN ('paid', 'shipped');

DROP TABLE _first; DROP TABLE _last; DROP TABLE _prov;

CREATE VIEW sales_by_category AS
SELECT c.name AS category, COUNT(DISTINCT o.id) AS orders, SUM(i.qty) AS units, SUM(i.qty * i.unit_price) AS revenue
FROM order_items i
JOIN orders o ON o.id = i.order_id AND o.status <> 'cancelled'
JOIN products p ON p.id = i.product_id
JOIN categories c ON c.id = p.category_id
GROUP BY c.name;

CREATE TRIGGER trg_items_stock AFTER INSERT ON order_items
BEGIN
  UPDATE products SET stock = stock - NEW.qty WHERE id = NEW.product_id;
END;
