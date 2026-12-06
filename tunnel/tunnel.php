<?php
/**
 * DBX tunnel — lets the DBX app reach this site's database over HTTP(S).
 *
 * Upload this file to the web host, then paste its URL into the connection
 * in DBX. Every request is encrypted and authenticated with the key below;
 * anything else gets a plain "404 Not Found", so the file does not reveal
 * itself. Delete it (or use "remove tunnel" in DBX) when you are done.
 *
 * Requires PHP 7.4+ with PDO, and openssl or sodium.
 */
$DBX_CONFIG = array(
    'key'         => '',      // base64 key shared with DBX; empty = tunnel switched off
    'readonly'    => false,   // true = refuse anything that writes
    'site_config' => false,   // true = may use this site's own DB settings (Kotchasan, WordPress, Laravel)
    'allow_ips'   => array(), // e.g. array('203.0.113.7', '198.51.100.0/24'); empty = any address
    'expires'     => 0,       // unix time after which the tunnel stops answering; 0 = never
);

// ---------------------------------------------------------------------------
// Nothing to edit below this line.

define('DBX_TUNNEL_VERSION', 1);

class DbxError extends Exception
{
    public $dbxCode;

    public function __construct($code, $message)
    {
        parent::__construct($message);
        $this->dbxCode = $code;
    }
}

dbx_main($DBX_CONFIG);

function dbx_not_found()
{
    if (!headers_sent()) {
        http_response_code(404);
        header('Content-Type: text/html; charset=iso-8859-1');
    }
    echo "<!DOCTYPE HTML PUBLIC \"-//IETF//DTD HTML 2.0//EN\">\n<html><head>\n<title>404 Not Found</title>\n</head><body>\n<h1>Not Found</h1>\n<p>The requested URL was not found on this server.</p>\n</body></html>\n";
    exit;
}

function dbx_main($cfg)
{
    @ini_set('display_errors', '0');
    if (!isset($_SERVER['REQUEST_METHOD']) || $_SERVER['REQUEST_METHOD'] !== 'POST') {
        dbx_not_found();
    }
    $key = base64_decode((string) $cfg['key'], true);
    if ($key === false || strlen($key) !== 32) {
        dbx_not_found();
    }
    if (!empty($cfg['expires']) && time() > (int) $cfg['expires']) {
        dbx_not_found();
    }
    $ip = isset($_SERVER['REMOTE_ADDR']) ? $_SERVER['REMOTE_ADDR'] : '';
    if (!empty($cfg['allow_ips']) && !dbx_ip_allowed($ip, $cfg['allow_ips'])) {
        dbx_not_found();
    }
    $opened = dbx_open($key, file_get_contents('php://input'));
    if ($opened === null) {
        dbx_not_found();
    }
    list($plain, $cipher) = $opened;
    $req = json_decode($plain, true);
    if (!is_array($req)) {
        dbx_not_found();
    }
    // The request is authentic from here on, so errors are reported (encrypted).
    try {
        $ts = isset($req['ts']) ? (int) $req['ts'] : 0;
        if (abs(time() - $ts) > 300) {
            throw new DbxError('CLOCK', 'server time is ' . gmdate('Y-m-d H:i:s') . ' UTC');
        }
        dbx_replay_check($key, isset($req['id']) ? (string) $req['id'] : '');
        @set_time_limit(0);
        $op = isset($req['op']) ? $req['op'] : '';
        if ($op === 'ping') {
            $resp = dbx_op_ping($cfg, $req);
        } elseif ($op === 'exec') {
            $resp = dbx_op_exec($cfg, $req);
        } elseif ($op === 'remove') {
            $resp = array('removed' => @unlink(__FILE__));
        } else {
            throw new DbxError('OP', 'unknown operation');
        }
        $resp['ok'] = true;
    } catch (DbxError $e) {
        $resp = array('ok' => false, 'code' => $e->dbxCode, 'error' => $e->getMessage());
    } catch (Throwable $e) {
        $resp = array('ok' => false, 'code' => 'ERROR', 'error' => dbx_clean_error($e));
    }
    dbx_send($key, $cipher, $resp);
}

// $list holds single addresses and CIDR ranges, IPv4 or IPv6.
function dbx_ip_allowed($ip, $list)
{
    $bin = @inet_pton($ip);
    if ($bin === false) {
        return false;
    }
    if (strlen($bin) === 16 && substr($bin, 0, 12) === str_repeat("\0", 10) . "\xff\xff") {
        $bin = substr($bin, 12); // ::ffff:a.b.c.d
    }
    foreach ($list as $rule) {
        $parts = explode('/', trim((string) $rule), 2);
        $net = @inet_pton($parts[0]);
        if ($net === false || strlen($net) !== strlen($bin)) {
            continue;
        }
        $bits = isset($parts[1]) ? (int) $parts[1] : strlen($net) * 8;
        if ($bits < 0 || $bits > strlen($net) * 8) {
            continue;
        }
        $whole = (int) ($bits / 8);
        if (substr($bin, 0, $whole) !== substr($net, 0, $whole)) {
            continue;
        }
        $rest = $bits % 8;
        if ($rest === 0) {
            return true;
        }
        $mask = (0xff << (8 - $rest)) & 0xff;
        if ((ord($bin[$whole]) & $mask) === (ord($net[$whole]) & $mask)) {
            return true;
        }
    }
    return false;
}

function dbx_open($key, $body)
{
    if (!is_string($body) || strlen($body) < 40 || substr($body, 0, 4) !== 'DBX1') {
        return null;
    }
    $c = $body[4];
    $aad = substr($body, 0, 5);
    $plain = false;
    if ($c === 'A') {
        if (!function_exists('openssl_decrypt')) {
            return null;
        }
        $plain = openssl_decrypt(substr($body, 17, -16), 'aes-256-gcm', $key, OPENSSL_RAW_DATA, substr($body, 5, 12), substr($body, -16), $aad);
    } elseif ($c === 'X') {
        if (!function_exists('sodium_crypto_aead_xchacha20poly1305_ietf_decrypt')) {
            return null;
        }
        $plain = sodium_crypto_aead_xchacha20poly1305_ietf_decrypt(substr($body, 29), $aad, substr($body, 5, 24), $key);
    }
    if (!is_string($plain) || $plain === '') {
        return null;
    }
    if ($plain[0] === 'J') {
        return array(substr($plain, 1), $c);
    }
    if ($plain[0] === 'Z' && function_exists('gzuncompress')) {
        $json = @gzuncompress(substr($plain, 1));
        return $json === false ? null : array($json, $c);
    }
    return null;
}

function dbx_send($key, $c, $resp)
{
    $flags = JSON_UNESCAPED_UNICODE | JSON_UNESCAPED_SLASHES;
    if (defined('JSON_INVALID_UTF8_SUBSTITUTE')) {
        $flags |= JSON_INVALID_UTF8_SUBSTITUTE;
    }
    $json = json_encode($resp, $flags);
    if ($json === false) {
        $json = json_encode(array('ok' => false, 'code' => 'JSON', 'error' => json_last_error_msg()));
    }
    $plain = (strlen($json) > 1024 && function_exists('gzcompress')) ? 'Z' . gzcompress($json, 1) : 'J' . $json;
    if ($c === 'A') {
        $iv = random_bytes(12);
        $tag = '';
        $ct = openssl_encrypt($plain, 'aes-256-gcm', $key, OPENSSL_RAW_DATA, $iv, $tag, 'DBX1A', 16);
        $out = 'DBX1A' . $iv . $ct . $tag;
    } else {
        $nonce = random_bytes(24);
        $out = 'DBX1X' . $nonce . sodium_crypto_aead_xchacha20poly1305_ietf_encrypt($plain, 'DBX1X', $nonce, $key);
    }
    while (ob_get_level() > 0) {
        ob_end_clean();
    }
    header('Content-Type: application/octet-stream');
    header('Cache-Control: no-store');
    header('X-Robots-Tag: noindex');
    header('Content-Length: ' . strlen($out));
    echo $out;
}

function dbx_replay_check($key, $id)
{
    if ($id === '' || strlen($id) > 64) {
        throw new DbxError('REPLAY', 'missing request id');
    }
    $dirs = array(sys_get_temp_dir());
    $sp = (string) ini_get('session.save_path');
    if ($sp !== '') {
        $parts = explode(';', $sp);
        $dirs[] = end($parts);
    }
    $dir = '';
    foreach ($dirs as $d) {
        if ($d !== '' && @is_dir($d) && @is_writable($d)) {
            $dir = $d;
            break;
        }
    }
    if ($dir === '') {
        return; // nowhere to remember ids; the 5-minute clock window still applies
    }
    $file = rtrim($dir, '/\\') . DIRECTORY_SEPARATOR . 'dbx_' . substr(hash('sha256', $key), 0, 16) . '.ids';
    $fh = @fopen($file, 'c+');
    if (!$fh) {
        return;
    }
    flock($fh, LOCK_EX);
    $now = time();
    $keep = array();
    $seen = false;
    foreach (explode("\n", (string) stream_get_contents($fh)) as $line) {
        $p = explode(' ', $line, 2);
        if (count($p) !== 2 || (int) $p[0] < $now - 600) {
            continue;
        }
        if ($p[1] === $id) {
            $seen = true;
        }
        $keep[] = $line;
    }
    if (!$seen) {
        $keep[] = $now . ' ' . $id;
    }
    ftruncate($fh, 0);
    rewind($fh);
    fwrite($fh, implode("\n", $keep) . "\n");
    fflush($fh);
    flock($fh, LOCK_UN);
    fclose($fh);
    if ($seen) {
        throw new DbxError('REPLAY', 'request already used');
    }
}

function dbx_clean_error($e)
{
    $m = $e->getMessage();
    // pgsql: "SQLSTATE[42P01]: Undefined table: 7 ERROR:  relation ... " -> "relation ..."
    if (preg_match('/^SQLSTATE\[[0-9A-Z]+\]: [^:]+: \d+ ERROR:\s+(.*)$/s', $m, $mm)) {
        return trim($mm[1]);
    }
    // "SQLSTATE[42S02]: Base table or view not found: 1146 Table ..." -> keep the useful part
    if (preg_match('/^SQLSTATE\[[0-9A-Z]+\]: [^:]+: (\d+ .*)$/s', $m, $mm)) {
        return 'Error ' . $mm[1];
    }
    return $m;
}

function dbx_site_config()
{
    $dirs = array(__DIR__, dirname(__DIR__), dirname(dirname(__DIR__)));
    foreach ($dirs as $d) {
        $f = $d . '/settings/database.php';
        if (is_file($f)) {
            $a = include $f;
            if (is_array($a) && isset($a['mysql']) && is_array($a['mysql'])) {
                $m = $a['mysql'];
                return array(
                    'driver' => (isset($m['dbdriver']) && $m['dbdriver'] === 'pgsql') ? 'pgsql' : 'mysql',
                    'host' => isset($m['hostname']) ? $m['hostname'] : 'localhost',
                    'port' => isset($m['port']) ? (int) $m['port'] : 0,
                    'user' => isset($m['username']) ? $m['username'] : '',
                    'pass' => isset($m['password']) ? $m['password'] : '',
                    'dbname' => isset($m['dbname']) ? $m['dbname'] : '',
                    'prefix' => isset($m['prefix']) ? $m['prefix'] : '',
                    'source' => 'Kotchasan settings/database.php',
                );
            }
        }
        $f = $d . '/wp-config.php';
        if (is_file($f)) {
            $src = (string) file_get_contents($f);
            $get = function ($name) use ($src) {
                return preg_match("/define\\(\\s*['\"]" . $name . "['\"]\\s*,\\s*['\"](.*?)['\"]\\s*\\)/", $src, $m) ? stripcslashes($m[1]) : '';
            };
            $host = $get('DB_HOST');
            $port = 0;
            if (preg_match('/^(.*):(\d+)$/', $host, $hm)) {
                $host = $hm[1];
                $port = (int) $hm[2];
            }
            $prefix = preg_match('/\$table_prefix\s*=\s*[\'"](.*?)[\'"]/', $src, $pm) ? $pm[1] : 'wp_';
            return array('driver' => 'mysql', 'host' => $host ?: 'localhost', 'port' => $port, 'user' => $get('DB_USER'),
                'pass' => $get('DB_PASSWORD'), 'dbname' => $get('DB_NAME'), 'prefix' => $prefix, 'source' => 'WordPress wp-config.php');
        }
        $f = $d . '/.env';
        if (is_file($f)) {
            $env = array();
            foreach (file($f, FILE_IGNORE_NEW_LINES | FILE_SKIP_EMPTY_LINES) as $line) {
                if (preg_match('/^\s*([A-Z_]+)\s*=\s*(.*)$/', $line, $m)) {
                    $env[$m[1]] = trim(trim($m[2]), "\"'");
                }
            }
            if (isset($env['DB_CONNECTION'])) {
                $drv = $env['DB_CONNECTION'] === 'pgsql' ? 'pgsql' : ($env['DB_CONNECTION'] === 'sqlite' ? 'sqlite' : 'mysql');
                return array('driver' => $drv, 'host' => isset($env['DB_HOST']) ? $env['DB_HOST'] : 'localhost',
                    'port' => isset($env['DB_PORT']) ? (int) $env['DB_PORT'] : 0, 'user' => isset($env['DB_USERNAME']) ? $env['DB_USERNAME'] : '',
                    'pass' => isset($env['DB_PASSWORD']) ? $env['DB_PASSWORD'] : '', 'dbname' => isset($env['DB_DATABASE']) ? $env['DB_DATABASE'] : '',
                    'path' => isset($env['DB_DATABASE']) ? $env['DB_DATABASE'] : '', 'prefix' => '', 'source' => 'Laravel .env');
            }
        }
    }
    return null;
}

function dbx_conn_details($cfg, $req)
{
    if (isset($req['conn']) && is_array($req['conn'])) {
        return $req['conn'];
    }
    if (empty($cfg['site_config'])) {
        throw new DbxError('NOCONN', 'no connection details were sent and site_config is off in tunnel.php');
    }
    $c = dbx_site_config();
    if (!$c) {
        throw new DbxError('NOCONN', 'no settings/database.php, wp-config.php or .env found next to tunnel.php');
    }
    return $c;
}

// PHP 8.4 moved the MySQL attributes to Pdo\Mysql; older versions only have PDO::MYSQL_ATTR_*.
function dbx_my($name)
{
    foreach (array('Pdo\\Mysql::ATTR_' . $name, 'PDO::MYSQL_ATTR_' . $name) as $c) {
        if (defined($c)) {
            return constant($c);
        }
    }
    return null;
}

function dbx_connect($cfg, $req)
{
    if (!class_exists('PDO')) {
        throw new DbxError('DRIVER', 'PDO is not installed');
    }
    $c = dbx_conn_details($cfg, $req);
    $driver = isset($c['driver']) ? $c['driver'] : 'mysql';
    $db = isset($req['db']) ? (string) $req['db'] : '';
    if (!in_array($driver, PDO::getAvailableDrivers(), true)) {
        throw new DbxError('DRIVER', 'pdo_' . $driver . ' is not installed');
    }
    $host = isset($c['host']) && $c['host'] !== '' ? $c['host'] : 'localhost';
    $user = isset($c['user']) ? $c['user'] : '';
    $pass = isset($c['pass']) ? $c['pass'] : '';
    $opts = array(PDO::ATTR_ERRMODE => PDO::ERRMODE_EXCEPTION, PDO::ATTR_TIMEOUT => 15);
    if ($driver === 'mysql') {
        $dsn = 'mysql:charset=utf8mb4;' . ($host[0] === '/' ? 'unix_socket=' . $host : 'host=' . $host);
        if (!empty($c['port'])) {
            $dsn .= ';port=' . (int) $c['port'];
        }
        $opts[dbx_my('USE_BUFFERED_QUERY')] = false;
        $opts[dbx_my('FOUND_ROWS')] = true;
        if (dbx_my('MULTI_STATEMENTS') !== null) {
            $opts[dbx_my('MULTI_STATEMENTS')] = false;
        }
        $pdo = new PDO($dsn, $user, $pass, $opts);
        if ($db === '' && !empty($c['dbname']) && !isset($req['conn'])) {
            $db = $c['dbname'];
        }
        if ($db !== '') {
            $pdo->exec('USE `' . str_replace('`', '``', $db) . '`');
        }
    } elseif ($driver === 'pgsql') {
        if ($db === '') {
            $db = !empty($c['dbname']) ? $c['dbname'] : 'postgres';
        }
        $q = function ($v) {
            return "'" . str_replace(array('\\', "'"), array('\\\\', "\\'"), $v) . "'";
        };
        $dsn = 'pgsql:host=' . $q($host) . ';dbname=' . $q($db);
        if (!empty($c['port'])) {
            $dsn .= ';port=' . (int) $c['port'];
        }
        $pdo = new PDO($dsn, $user, $pass, $opts);
    } elseif ($driver === 'sqlite') {
        $path = isset($c['path']) ? (string) $c['path'] : '';
        if ($path === '') {
            throw new DbxError('NOCONN', 'no SQLite file path');
        }
        if ($path[0] !== '/' && !preg_match('/^[A-Za-z]:[\\\\\/]/', $path)) {
            $path = __DIR__ . '/' . $path;
        }
        if (!is_file($path)) {
            throw new DbxError('NOCONN', 'SQLite file not found: ' . $path);
        }
        $pdo = new PDO('sqlite:' . $path, null, null, $opts);
        $pdo->exec('PRAGMA foreign_keys = ON');
    } else {
        throw new DbxError('DRIVER', 'unsupported driver ' . $driver);
    }
    return array($pdo, $driver);
}

function dbx_op_ping($cfg, $req)
{
    $info = array(
        'version' => DBX_TUNNEL_VERSION,
        'php' => PHP_VERSION,
        'sapi' => PHP_SAPI,
        'server' => isset($_SERVER['SERVER_SOFTWARE']) ? $_SERVER['SERVER_SOFTWARE'] : '',
        'os' => PHP_OS,
        'drivers' => class_exists('PDO') ? PDO::getAvailableDrivers() : array(),
        'ext' => array(
            'openssl' => function_exists('openssl_encrypt'),
            'sodium' => function_exists('sodium_crypto_aead_xchacha20poly1305_ietf_encrypt'),
            'zlib' => function_exists('gzcompress'),
        ),
        'limits' => array(
            'memory_limit' => (string) ini_get('memory_limit'),
            'max_execution_time' => (string) ini_get('max_execution_time'),
            'post_max_size' => (string) ini_get('post_max_size'),
            'upload_max_filesize' => (string) ini_get('upload_max_filesize'),
        ),
        'readonly' => !empty($cfg['readonly']),
        'siteConfig' => !empty($cfg['site_config']),
        'time' => time(),
    );
    if (!empty($cfg['site_config'])) {
        $sc = dbx_site_config();
        if ($sc) {
            $info['site'] = array('source' => $sc['source'], 'driver' => $sc['driver'], 'host' => (string) $sc['host'],
                'dbname' => (string) $sc['dbname'], 'prefix' => (string) $sc['prefix']);
        }
    }
    if (!empty($req['connect'])) {
        try {
            list($pdo) = dbx_connect($cfg, $req);
            $info['serverVersion'] = (string) $pdo->getAttribute(PDO::ATTR_SERVER_VERSION);
        } catch (Throwable $e) {
            $info['connectError'] = dbx_clean_error($e);
        }
    }
    return $info;
}

function dbx_is_read($sql)
{
    $s = preg_replace('~^(\s+|--[^\n]*\n?|#[^\n]*\n?|/\*.*?\*/|\()+~s', '', $sql);
    if (!preg_match('/^([A-Za-z]+)/', $s, $m)) {
        return true;
    }
    $w = strtoupper($m[1]);
    if (in_array($w, array('SHOW', 'DESCRIBE', 'DESC', 'EXPLAIN', 'VALUES', 'TABLE', 'HELP', 'USE', 'WITH'), true)) {
        return true;
    }
    if ($w === 'SELECT') {
        return !preg_match('/\bINTO\b/i', $s);
    }
    if ($w === 'PRAGMA') {
        return strpos($s, '=') === false;
    }
    return false;
}

function dbx_cell($v, &$budget)
{
    if ($v === null) {
        $budget -= 4;
        return null;
    }
    if (is_resource($v)) {
        $v = stream_get_contents($v);
    }
    if (is_bool($v)) {
        return $v ? 'true' : 'false';
    }
    if (!is_string($v)) {
        $v = (string) $v;
    }
    $n = strlen($v);
    $budget -= $n;
    if (strpos($v, "\0") !== false || !preg_match('//u', $v)) {
        return $n > 1048576 ? array('b' => '', 'n' => $n) : array('b' => base64_encode($v), 'n' => $n);
    }
    return $v;
}

function dbx_bind($stmt, $i, $p)
{
    if ($p === null) {
        $stmt->bindValue($i, null, PDO::PARAM_NULL);
    } elseif (is_array($p) && isset($p['b'])) {
        $stmt->bindValue($i, base64_decode($p['b']), PDO::PARAM_LOB);
    } elseif (is_bool($p)) {
        $stmt->bindValue($i, $p, PDO::PARAM_BOOL);
    } else {
        $stmt->bindValue($i, (string) $p, PDO::PARAM_STR);
    }
}

function dbx_op_exec($cfg, $req)
{
    $stmts = isset($req['stmts']) && is_array($req['stmts']) ? $req['stmts'] : array();
    $readonly = !empty($cfg['readonly']);
    if ($readonly) {
        foreach ($stmts as $st) {
            if (!dbx_is_read(isset($st['sql']) ? (string) $st['sql'] : '')) {
                throw new DbxError('READONLY', 'refused: ' . substr((string) $st['sql'], 0, 80));
            }
        }
    }
    list($pdo, $driver) = dbx_connect($cfg, $req);
    $tx = !empty($req['tx']);
    $limit = isset($req['limit']) ? (int) $req['limit'] : 1000;
    $budget = isset($req['maxBytes']) ? (int) $req['maxBytes'] : 8388608;
    $stop = !empty($req['stopOnError']);
    $requireRow = !empty($req['requireRow']);
    if ($readonly && $driver !== 'sqlite') {
        $pdo->exec($driver === 'mysql' ? 'START TRANSACTION READ ONLY' : 'BEGIN READ ONLY');
    } elseif ($tx) {
        $pdo->beginTransaction();
    }
    $results = array();
    $failed = false;
    $count = count($stmts);
    foreach ($stmts as $k => $st) {
        $sql = isset($st['sql']) ? (string) $st['sql'] : '';
        $params = isset($st['params']) && is_array($st['params']) ? $st['params'] : array();
        $r = array('sql' => $sql, 'hasRows' => false, 'more' => false, 'affected' => 0, 'insertId' => 0);
        $t0 = microtime(true);
        try {
            if ($params) {
                $s = $pdo->prepare($sql);
                foreach (array_values($params) as $i => $p) {
                    dbx_bind($s, $i + 1, $p);
                }
                $s->execute();
            } elseif (!empty($st['rows'])) {
                $s = $pdo->query($sql);
            } else {
                $s = null;
                $r['affected'] = (int) $pdo->exec($sql);
            }
            if ($s !== null && $s->columnCount() > 0) {
                $r['hasRows'] = true;
                $cols = array();
                for ($i = 0, $n = $s->columnCount(); $i < $n; $i++) {
                    $m = @$s->getColumnMeta($i);
                    $cols[] = array('name' => $m && isset($m['name']) ? $m['name'] : 'col' . $i,
                        'type' => $m && isset($m['native_type']) ? (string) $m['native_type'] : '');
                }
                $r['columns'] = $cols;
                $rows = array();
                while (true) {
                    if (($limit >= 0 && count($rows) >= $limit) || $budget <= 0) {
                        if ($s->fetch(PDO::FETCH_NUM) !== false) {
                            $r['more'] = true;
                        }
                        break;
                    }
                    $row = $s->fetch(PDO::FETCH_NUM);
                    if ($row === false) {
                        break;
                    }
                    foreach ($row as $j => $v) {
                        $row[$j] = dbx_cell($v, $budget);
                    }
                    $rows[] = $row;
                }
                $r['rows'] = $rows;
                if ($driver === 'mysql') {
                    try {
                        while ($s->nextRowset()) {
                        }
                    } catch (Throwable $e) {
                    }
                }
                if ($k < $count - 1) {
                    $s->closeCursor();
                }
            } elseif ($s !== null) {
                $r['affected'] = $s->rowCount();
            }
            if ($s === null || !$r['hasRows']) {
                if ($driver !== 'pgsql') {
                    $id = $pdo->lastInsertId();
                    $r['insertId'] = is_numeric($id) ? (int) $id : 0;
                }
            }
            if ($requireRow && !$r['hasRows'] && $r['affected'] === 0) {
                $r['error'] = 'NOROW';
                $failed = true;
            }
        } catch (Throwable $e) {
            $r['error'] = dbx_clean_error($e);
            $failed = true;
        }
        $r['ms'] = round((microtime(true) - $t0) * 1000, 3);
        $results[] = $r;
        if ($failed && ($stop || $tx)) {
            break;
        }
    }
    if ($readonly && $driver !== 'sqlite') {
        $pdo->exec('ROLLBACK');
    } elseif ($tx) {
        if ($failed) {
            $pdo->rollBack();
        } else {
            $pdo->commit();
        }
    }
    return array('results' => $results);
}
