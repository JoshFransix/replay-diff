<?php

use Symfony\Component\Mailer\Mailer;
use Symfony\Component\Mailer\Transport;
use Symfony\Component\Mime\Email;

require __DIR__.'/vendor/autoload.php';

function db(): PDO
{
    static $db;

    return $db ??= new PDO(getenv('DATABASE_DSN'), options: [PDO::ATTR_DEFAULT_FETCH_MODE => PDO::FETCH_ASSOC]);
}

function query(string $sql, array $values = []): array
{
    $statement = db()->prepare($sql);
    $statement->execute($values);

    return $statement->fetchAll();
}

function charge(int $order, int $amount): void
{
    $call = curl_init('https://api.payments.test/v1/charges');
    curl_setopt_array($call, [
        CURLOPT_POSTFIELDS => json_encode(['order' => $order, 'amount' => $amount / 100]),
        CURLOPT_HTTPHEADER => ['Content-Type: application/json'],
        CURLOPT_RETURNTRANSFER => true,
    ]);
    if (curl_exec($call) === false) {
        throw new RuntimeException(curl_error($call));
    }
}

function placeOrder(array $input): array
{
    [$order] = query('insert into orders (customer_id, amount) values (?, ?) returning id', [$input['customer_id'], $input['amount']]);
    [$customer] = query('select email from customers where id = ?', [$input['customer_id']]);
    charge($order['id'], $input['amount']);

    $mailer = new Mailer(Transport::fromDsn(getenv('MAILER_DSN')));
    $email = (new Email())
        ->from('shop@example.test')
        ->to($customer['email'])
        ->subject("Order {$order['id']} confirmed")
        ->text('Thank you for your order.');
    $mailer->send($email);
    $mailer->send($email);

    return $order;
}

function orders(): array
{
    $orders = query('select id, amount, customer_id from orders order by id');

    return array_map(fn (array $order) => [
        'id' => $order['id'],
        'amount' => $order['amount'],
        'customer' => query('select name from customers where id = ?', [$order['customer_id']])[0]['name'],
    ], $orders);
}

$body = match ("{$_SERVER['REQUEST_METHOD']} {$_SERVER['REQUEST_URI']}") {
    'GET /health' => query('select 1 as ok'),
    'GET /orders' => orders(),
    'POST /orders' => placeOrder(json_decode(file_get_contents('php://input'), true)),
};
header('Content-Type: application/json');
echo json_encode($body);
