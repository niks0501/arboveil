<?php
header('Content-Type: application/json');

function loadEnvMap($path) {
    $env = [];
    if (!file_exists($path)) return $env;
    foreach (file($path, FILE_IGNORE_NEW_LINES | FILE_SKIP_EMPTY_LINES) as $line) {
        $trim = trim($line);
        if ($trim === '' || $trim[0] === '#') continue;
        $pos = strpos($trim, '=');
        if ($pos === false) continue;
        $k = trim(substr($trim, 0, $pos));
        $v = trim(substr($trim, $pos + 1), " \t\"'");
        $env[$k] = $v;
    }
    return $env;
}

$dotenv = loadEnvMap(dirname(__DIR__) . '/.env');
$get = function($k, $def = '') use ($dotenv) {
    $v = getenv($k);
    if ($v !== false && $v !== '') return $v;
    return $dotenv[$k] ?? $def;
};

$uri = parse_url($_SERVER['REQUEST_URI'], PHP_URL_PATH);
$worktree = $get('ARBOVEIL_WORKTREE', 'unknown');
$hotFile = __DIR__ . '/hot';
$hotVal = file_exists($hotFile) ? trim(file_get_contents($hotFile)) : '';

if ($uri === '/up') {
    echo json_encode(['ok' => true, 'worktree' => $worktree, 'db' => $get('DB_DATABASE'), 'hot' => $hotVal]);
    exit;
}

if ($uri === '/tasks') {
    $host = $get('DB_HOST', '127.0.0.1');
    $port = $get('DB_PORT', '3306');
    $db   = $get('DB_DATABASE', '');
    $user = $get('DB_USERNAME', 'root');
    $pass = $get('DB_PASSWORD', '');
    $pdo = new PDO("mysql:host=$host;port=$port;dbname=$db;charset=utf8mb4", $user, $pass, [
        PDO::ATTR_ERRMODE => PDO::ERRMODE_EXCEPTION,
    ]);
    if ($_SERVER['REQUEST_METHOD'] === 'POST') {
        $body = json_decode(file_get_contents('php://input'), true) ?: [];
        $stmt = $pdo->prepare("INSERT INTO tasks (title, worktree) VALUES (?, ?)");
        $stmt->execute([$body['title'] ?? 'untitled', $worktree]);
    }
    $rows = $pdo->query("SELECT id, title, worktree FROM tasks ORDER BY id ASC")->fetchAll(PDO::FETCH_ASSOC);
    echo json_encode(['ok' => true, 'worktree' => $worktree, 'db' => $db, 'hot' => $hotVal, 'tasks' => $rows]);
    exit;
}

echo json_encode(['ok' => true, 'app' => 'laravel-vite-mysql-fixture', 'worktree' => $worktree, 'app_url' => $get('APP_URL'), 'hot' => $hotVal]);
