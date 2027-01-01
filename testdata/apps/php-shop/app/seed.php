<?php

$db = new PDO(getenv('DATABASE_DSN'));
$customer = $db->prepare('insert into customers (name, email) values (?, ?)');
$order = $db->prepare('insert into orders (customer_id, amount) values (?, ?)');
for ($i = 1; $i <= 4; $i++) {
    $customer->execute([bin2hex(random_bytes(8)), "customer$i@example.test"]);
    $order->execute([$i, random_int(100, 9999)]);
}
