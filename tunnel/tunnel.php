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
    'key'           => /* DBX_KEY */ '',
    'external_key'  => /* DBX_EXTERNAL */ false, // read DBX_TUNNEL_KEY from the PHP environment
    'readonly'      => /* DBX_READONLY */ true,
    'site_config'   => /* DBX_SITE */ false,
    'client_target' => /* DBX_CLIENT */ false,
    'target'        => /* DBX_TARGET */ array(),
    'allow_ips'     => /* DBX_IPS */ array(),
    'expires'       => /* DBX_EXPIRES */ 0, // unix time; 0 = unconfigured template (disabled), -1 = never expires
);

// ---------------------------------------------------------------------------
// Nothing to edit below this line.

define('DBX_TUNNEL_VERSION', 2);
define('DBX_WIRE_LIMIT', 16 * 1024 * 1024);
define('DBX_DATA_LIMIT', 8 * 1024 * 1024);
define('DBX_MAX_ROWS', 10000);
define('DBX_MAX_STATEMENTS', 1000);
define('DBX_TIMEOUT', 30);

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
    $localTest = PHP_SAPI === 'cli-server' && in_array($_SERVER['SERVER_NAME'] ?? '', array('127.0.0.1', '::1', '[::1]'), true) &&
        in_array($_SERVER['REMOTE_ADDR'] ?? '', array('127.0.0.1', '::1'), true);
    if (!$localTest && !in_array(strtolower((string) ($_SERVER['HTTPS'] ?? '')), array('on', '1'), true)) {
        dbx_not_found();
    }
    $encoded = $cfg['external_key'] ? getenv('DBX_TUNNEL_KEY') : $cfg['key'];
    $key = base64_decode((string) $encoded, true);
    if ($key === false || strlen($key) !== 32) {
        dbx_not_found();
    }
    if ((int) $cfg['expires'] !== -1 && time() >= (int) $cfg['expires']) {
        dbx_not_found();
    }
    $ip = isset($_SERVER['REMOTE_ADDR']) ? $_SERVER['REMOTE_ADDR'] : '';
    if (!empty($cfg['allow_ips']) && !dbx_ip_allowed($ip, $cfg['allow_ips'])) {
        dbx_not_found();
    }
    if (ini_get('memory_limit') === '-1') { ini_set('memory_limit', '128M'); }
    if ((int) ($_SERVER['CONTENT_LENGTH'] ?? 0) > DBX_WIRE_LIMIT) {
        dbx_not_found();
    }
    $body = file_get_contents('php://input', false, null, 0, DBX_WIRE_LIMIT + 1);
    if ($body === false || strlen($body) > DBX_WIRE_LIMIT) {
        dbx_not_found();
    }
    $opened = dbx_open($key, $body);
    unset($body);
    if ($opened === null) {
        dbx_not_found();
    }
    list($plain, $cipher) = $opened;
    $req = json_decode($plain, true, 32);
    unset($plain, $opened);
    if (!is_array($req) || ($req['v'] ?? 0) !== DBX_TUNNEL_VERSION ||
        !is_string($req['id'] ?? null) || !preg_match('/^[a-f0-9]{24}$/D', $req['id']) ||
        !is_string($req['op'] ?? null)) {
        dbx_not_found();
    }
    // The request is authentic from here on, so errors are reported (encrypted).
    try {
        $ts = isset($req['ts']) ? (int) $req['ts'] : 0;
        if (abs(time() - $ts) > 300) {
            throw new DbxError('CLOCK', 'server time is ' . gmdate('Y-m-d H:i:s') . ' UTC');
        }
        dbx_replay_check($key, $req['id']);
        $timeout = (int) ini_get('max_execution_time');
        if ($timeout <= 0 || $timeout > DBX_TIMEOUT) {
            set_time_limit(DBX_TIMEOUT);
        }
        $op = $req['op'];
        if ($op === 'ping') {
            $resp = dbx_op_ping($cfg, $req);
        } elseif ($op === 'exec') {
            $resp = dbx_op_exec($cfg, $req);
        } elseif ($op === 'remove') {
            if (!@unlink(__FILE__)) {
                throw new DbxError('REMOVE', 'ลบไฟล์ไม่ได้ กรุณาลบผ่าน SFTP หรือ File Manager');
            }
            $resp = array('removed' => true);
        } else {
            throw new DbxError('OP', 'unknown operation');
        }
        $resp['ok'] = true;
    } catch (DbxError $e) {
        $resp = array('ok' => false, 'code' => $e->dbxCode, 'error' => $e->getMessage());
    } catch (Throwable $e) {
        $resp = array('ok' => false, 'code' => 'ERROR', 'error' => dbx_clean_error($e));
    }
    $resp['id'] = $req['id'];
    $resp['op'] = $req['op'];
    if (getenv('DBX_AUDIT_LOG') === '1') {
        $ok = $resp['ok'] && empty($resp['connectError']);
        foreach ($resp['results'] ?? array() as $result) {
            if (!empty($result['error'])) { $ok = false; break; }
        }
        error_log('DBX ' . json_encode(array('time' => gmdate('c'), 'ip' => $ip,
            'keyId' => substr(hash('sha256', $key), 0, 16), 'id' => $req['id'],
            'op' => in_array($req['op'], array('ping', 'exec', 'remove'), true) ? $req['op'] : 'unknown',
            'database' => substr((string) ($req['db'] ?? ''), 0, 128), 'ok' => $ok)));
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
        if (isset($parts[1]) && !preg_match('/^[0-9]+$/D', $parts[1])) {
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
    if (!is_string($body) || strlen($body) < 40 || substr($body, 0, 4) !== 'DBX2') {
        return null;
    }
    $c = $body[4];
    $aad = substr($body, 0, 5) . ':request';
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
        $json = @gzuncompress(substr($plain, 1), DBX_WIRE_LIMIT);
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
    if ($json === false || strlen($json) > DBX_WIRE_LIMIT - 128) {
        $json = json_encode(array('id' => $resp['id'], 'op' => $resp['op'], 'ok' => false,
            'code' => 'LIMIT', 'error' => 'result exceeds tunnel response limit'));
    }
    $compressed = strlen($json) > 1024 && function_exists('gzcompress') ? gzcompress($json, 1) : false;
    $plain = is_string($compressed) && strlen($compressed) < strlen($json) ? 'Z' . $compressed : 'J' . $json;
    if ($c === 'A') {
        $iv = random_bytes(12);
        $tag = '';
        $ct = openssl_encrypt($plain, 'aes-256-gcm', $key, OPENSSL_RAW_DATA, $iv, $tag, 'DBX2A:response', 16);
        $out = 'DBX2A' . $iv . $ct . $tag;
    } else {
        $nonce = random_bytes(24);
        $out = 'DBX2X' . $nonce . sodium_crypto_aead_xchacha20poly1305_ietf_encrypt($plain, 'DBX2X:response', $nonce, $key);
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
    // One lock for all workers. Replace the ledger atomically so a failed
    // or interrupted update never erases the IDs of previous requests.
    $base = getenv('DBX_REPLAY_DIR') ?: sys_get_temp_dir();
    $dir = rtrim($base, '/\\') . '/dbx-' . hash('sha256', $key);
    $failure = new DbxError('REPLAY_STORE', 'ไม่สามารถบันทึกรหัสคำขออย่างปลอดภัย');
    if ((!@mkdir($dir, 0700) && !is_dir($dir)) || is_link($dir) ||
        (fileperms($dir) & 0077) !== 0 ||
        (function_exists('posix_geteuid') && fileowner($dir) !== posix_geteuid())) {
        throw $failure;
    }
    $lock = @fopen($dir . '/lock', 'c');
    if (!$lock || !flock($lock, LOCK_EX)) {
        throw $failure;
    }
    $tmp = null;
    try {
        $file = $dir . '/ids';
        $data = is_file($file) ? @file_get_contents($file, false, null, 0, 1048577) : '';
        if ($data === false || strlen($data) > 1048576) {
            throw $failure;
        }
        $now = time();
        $keep = '';
        foreach (explode("\n", $data) as $line) {
            if ($line === '') { continue; }
            if (!preg_match('/^(\d+) ([a-f0-9]{24})$/D', $line, $m)) { throw $failure; }
            if ((int) $m[1] < $now - 600) { continue; }
            if ($m[2] === $id) { throw new DbxError('REPLAY', 'request already used'); }
            $keep .= $line . "\n";
        }
        $keep .= $now . ' ' . $id . "\n";
        if (strlen($keep) > 1048576) { throw $failure; }
        $tmp = $dir . '/ids.next';
        if (@file_put_contents($tmp, $keep) !== strlen($keep) || !@rename($tmp, $file)) {
            throw $failure;
        }
    } finally {
        if ($tmp !== null && is_file($tmp)) { @unlink($tmp); }
        fclose($lock);
    }
}

function dbx_clean_error($e)
{
    $m = $e->getMessage();
    // sqlsrv: "SQLSTATE[42S02]: [Microsoft][ODBC Driver 18 for SQL Server][SQL Server]Invalid object name 'x'."
    if (preg_match('/^SQLSTATE\[[0-9A-Z]+\]: (?:\[[^\]]*\])+(.*)$/s', $m, $mm)) {
        return trim($mm[1]);
    }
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
                $drv = in_array($env['DB_CONNECTION'], array('pgsql', 'sqlite', 'sqlsrv'), true) ? $env['DB_CONNECTION'] : 'mysql';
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
    $sent = $req['conn'] ?? null;
    if ($cfg['site_config']) {
        if ($sent !== null) { throw new DbxError('TARGET', 'site settings cannot be overridden'); }
        $c = dbx_site_config();
        if (!$c) { throw new DbxError('NOCONN', 'ไม่พบค่าการเชื่อมต่อของเว็บไซต์'); }
    } elseif ($cfg['client_target']) {
        if (!is_array($sent)) { throw new DbxError('NOCONN', 'missing connection details'); }
        return $sent;
    } else {
        $c = $cfg['target'];
        if (empty($c['driver']) || !is_array($sent)) { throw new DbxError('TARGET', 'missing pinned target'); }
        // A target without dbname pins the server and the user, not the database:
        // every database this user can open is reachable, as on a direct connection.
        $anyDb = $c['driver'] !== 'sqlite' && (string) ($c['dbname'] ?? '') === '';
        foreach ($c as $field => $value) {
            if ($anyDb && $field === 'dbname') { continue; }
            if ((string) ($sent[$field] ?? '') !== (string) $value) {
                throw new DbxError('TARGET', 'connection differs from the tunnel target');
            }
        }
        $c['pass'] = $sent['pass'] ?? '';
        if ($anyDb) {
            $c['dbname'] = is_string($sent['dbname'] ?? null) ? $sent['dbname'] : '';
            if (!is_string($req['db'] ?? '')) { throw new DbxError('TARGET', 'invalid database name'); }
            return $c;
        }
    }
    $database = $c['driver'] === 'sqlite' ? 'main' : ($c['dbname'] ?? '');
    $requested = $req['db'] ?? '';
    if ($database === '' || !is_string($requested) || ($requested !== '' && $requested !== $database)) {
        throw new DbxError('TARGET', 'database differs from the tunnel target');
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
    if (strpbrk($host . $db . ($c['dbname'] ?? ''), ";\r\n\0") !== false) {
        throw new DbxError('TARGET', 'invalid database endpoint');
    }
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
        if ($db === '' && !empty($c['dbname']) && !$cfg['client_target']) {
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
        $path = realpath($path);
        if ($path === false || !is_file($path)) {
            throw new DbxError('NOCONN', 'SQLite file not found: ' . $path);
        }
        // PDO SQLite checks attached file names against open_basedir. Narrow
        // it before opening this request's connection, including for write jobs.
        if (strpos($path, PATH_SEPARATOR) !== false || @ini_set('open_basedir', $path) === false) {
            throw new DbxError('TARGET', 'cannot confine SQLite to its database file');
        }
        $flag = function ($name) {
            foreach (array('Pdo\\Sqlite::' . $name, 'PDO::SQLITE_' . $name) as $constant) {
                if (defined($constant)) { return constant($constant); }
            }
            throw new DbxError('DRIVER', 'PDO SQLite open flags are unavailable');
        };
        $opts[$flag('ATTR_OPEN_FLAGS')] = $flag($cfg['readonly'] ? 'OPEN_READONLY' : 'OPEN_READWRITE');
        $pdo = new PDO('sqlite:' . $path, null, null, $opts);
        $pdo->exec('PRAGMA foreign_keys = ON');
        if ($cfg['readonly']) { $pdo->exec('PRAGMA query_only = ON'); }
    } elseif ($driver === 'sqlsrv') {
        if ($db === '' && !empty($c['dbname']) && !$cfg['client_target']) {
            $db = $c['dbname'];
        }
        $server = $host;
        if (!empty($c['port']) && strpos($host, '\\') === false) {
            $server .= ',' . (int) $c['port'];
        }
        // The database usually sits next to the web server: encrypt, but
        // accept its self-signed certificate.
        $dsn = 'sqlsrv:Server=' . $server . ';LoginTimeout=15;TrustServerCertificate=1';
        if ($db !== '') {
            $dsn .= ';Database=' . $db;
        }
        $o = array(PDO::ATTR_ERRMODE => PDO::ERRMODE_EXCEPTION);
        if (defined('PDO::SQLSRV_ATTR_QUERY_TIMEOUT')) {
            $o[PDO::SQLSRV_ATTR_QUERY_TIMEOUT] = 30;
        }
        $pdo = new PDO($dsn, $user, $pass, $o);
    } else {
        throw new DbxError('DRIVER', 'unsupported driver ' . $driver);
    }
    if ($driver === 'pgsql') {
        $pdo->exec('SET statement_timeout = 30000');
    } elseif ($driver === 'mysql') {
        $maria = stripos($pdo->getAttribute(PDO::ATTR_SERVER_VERSION), 'mariadb') !== false;
        $pdo->exec($maria ? 'SET SESSION max_statement_time = 30' : 'SET SESSION max_execution_time = 30000');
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
        'expires' => $cfg['expires'],
        'clientIP' => $_SERVER['REMOTE_ADDR'] ?? '',
        'targetMode' => $cfg['site_config'] ? 'site' : ($cfg['client_target'] ? 'client' : 'fixed'),
        'target' => (object) $cfg['target'],
        'replayReady' => true,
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
        return false;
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

function dbx_cell($v, &$budget, $full)
{
    $budget -= 32; // account for the cell even for empty strings and booleans
    if ($v === null) {
        $budget -= 4;
        return null;
    }
    if (is_resource($v)) {
        $v = stream_get_contents($v, DBX_DATA_LIMIT + 1);
    }
    if (is_bool($v)) {
        return $v ? 'true' : 'false';
    }
    if (!is_string($v)) {
        $v = (string) $v;
    }
    $n = strlen($v);
    if ($n > DBX_DATA_LIMIT) { throw new DbxError('LIMIT', 'one cell exceeds the tunnel result limit'); }
    $budget -= $n;
    if (strpos($v, "\0") !== false || !preg_match('//u', $v)) {
        return ($n > 1048576 && !$full) ? array('b' => '', 'n' => $n) : array('b' => base64_encode($v), 'n' => $n);
    }
    return $v;
}

function dbx_bind($stmt, $i, $p, $driver = '')
{
    if ($p === null) {
        $stmt->bindValue($i, null, PDO::PARAM_NULL);
    } elseif (is_array($p) && isset($p['b'])) {
        $data = base64_decode($p['b']);
        if ($driver === 'sqlsrv' && defined('PDO::SQLSRV_ENCODING_BINARY')) {
            $stmt->bindParam($i, $data, PDO::PARAM_LOB, 0, PDO::SQLSRV_ENCODING_BINARY);
            return;
        }
        $stmt->bindValue($i, $data, PDO::PARAM_LOB);
    } elseif (is_bool($p)) {
        $stmt->bindValue($i, $p, PDO::PARAM_BOOL);
    } else {
        $stmt->bindValue($i, (string) $p, PDO::PARAM_STR);
    }
}

// dbx_read_set reads one result set within the row and byte budget.
function dbx_read_set($s, $limit, &$budget, $deadline, $full)
{
    $cols = array();
    for ($i = 0, $n = $s->columnCount(); $i < $n; $i++) {
        $m = @$s->getColumnMeta($i);
        $cols[] = array('name' => $m && isset($m['name']) ? $m['name'] : 'col' . $i,
            'type' => $m && isset($m['native_type']) ? (string) $m['native_type'] : '');
    }
    $rows = array();
    $more = false;
    while (true) {
        if (microtime(true) > $deadline) { throw new DbxError('LIMIT', 'query timed out'); }
        if (($limit >= 0 && count($rows) >= $limit) || $budget <= 0) {
            if ($s->fetch(PDO::FETCH_NUM) !== false) {
                $more = true;
            }
            break;
        }
        $row = $s->fetch(PDO::FETCH_NUM);
        if ($row === false) {
            break;
        }
        $remaining = $budget;
        foreach ($row as $j => $v) {
            $row[$j] = dbx_cell($v, $remaining, $full);
            if ($remaining < 0) { break; }
        }
        if ($remaining < 0) {
            if (!$rows) { throw new DbxError('LIMIT', 'one row exceeds the remaining result budget'); }
            $more = true;
            break;
        }
        $budget = $remaining;
        $rows[] = $row;
    }
    return array('columns' => $cols, 'rows' => $rows, 'more' => $more);
}

function dbx_op_exec($cfg, $req)
{
    $stmts = isset($req['stmts']) && is_array($req['stmts']) ? $req['stmts'] : array();
    if (!$stmts || count($stmts) > DBX_MAX_STATEMENTS) {
        throw new DbxError('LIMIT', 'batch must contain 1 to 1000 statements');
    }
    $deadline = microtime(true) + DBX_TIMEOUT;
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
    $limit = $limit < 0 ? DBX_MAX_ROWS : min($limit, DBX_MAX_ROWS);
    $budget = min(DBX_DATA_LIMIT, max(1, $budget));
    $stop = !empty($req['stopOnError']);
    $requireRow = !empty($req['requireRow']);
    $full = !empty($req['fullBinary']);
    if ($readonly && $driver === 'sqlsrv') {
        $pdo->beginTransaction(); // no READ ONLY transactions: everything is rolled back
    } elseif ($readonly && $driver !== 'sqlite') {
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
            if (microtime(true) > $deadline) { throw new DbxError('LIMIT', 'batch timed out'); }
            if ($params || $readonly) {
                $s = $pdo->prepare($sql);
                foreach (array_values($params) as $i => $p) {
                    dbx_bind($s, $i + 1, $p, $driver);
                }
                $s->execute();
            } elseif (!empty($st['rows'])) {
                $s = $pdo->query($sql);
            } else {
                $s = null;
                $r['affected'] = (int) $pdo->exec($sql);
            }
            if ($s !== null && $driver === 'sqlsrv') {
                // A T-SQL batch may start with statements that return no rows.
                while ($s->columnCount() === 0 && $s->nextRowset()) {
                }
            }
            if ($s !== null && $s->columnCount() > 0) {
                $r['hasRows'] = true;
                $set = dbx_read_set($s, $limit, $budget, $deadline, $full);
                $r['columns'] = $set['columns'];
                $r['rows'] = $set['rows'];
                $r['more'] = $set['more'];
                if ($driver === 'sqlsrv') {
                    $sets = array();
                    while ($s->nextRowset()) {
                        if ($s->columnCount() > 0) {
                            $x = dbx_read_set($s, $limit, $budget, $deadline, $full);
                            $sets[] = array('sql' => $sql, 'hasRows' => true, 'columns' => $x['columns'], 'rows' => $x['rows'], 'more' => $x['more'], 'affected' => 0, 'insertId' => 0);
                        }
                    }
                    if ($sets) {
                        $r['sets'] = $sets;
                    }
                }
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
                if ($driver !== 'pgsql' && $driver !== 'sqlsrv') {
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
    if ($readonly && $driver === 'sqlsrv') {
        if ($pdo->inTransaction()) {
            $pdo->rollBack();
        }
    } elseif ($readonly && $driver !== 'sqlite') {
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
