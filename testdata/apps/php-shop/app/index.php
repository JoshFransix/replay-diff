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
        CURLOPT_POSTFIELDS => json_encode(['order' => $order, 'amount' => $amount, 'currency' => 'eur']),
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
    $mailer->send((new Email())
        ->from('shop@example.test')
        ->to($customer['email'])
        ->subject("Order {$order['id']} confirmed")
        ->text('Thank you for your order.'));

    return $order;
}

function orders(): array
{
    return query('select o.id, o.amount, c.name as customer from orders o join customers c on c.id = o.customer_id order by o.id');
}

$body = match ("{$_SERVER['REQUEST_METHOD']} {$_SERVER['REQUEST_URI']}") {
    'GET /health' => query('select 1 as ok'),
    'GET /orders' => orders(),
    'POST /orders' => placeOrder(json_decode(file_get_contents('php://input'), true)),
};
header('Content-Type: application/json');
echo json_encode($body);
