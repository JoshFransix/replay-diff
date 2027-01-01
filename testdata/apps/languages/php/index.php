<?php

if ($_SERVER['REQUEST_URI'] === '/health') {
    return;
}

$call = curl_init('https://api.payments.test/v1/charges');
curl_setopt_array($call, [
    CURLOPT_POSTFIELDS => json_encode(['amount' => 100]),
    CURLOPT_HTTPHEADER => ['Content-Type: application/json'],
    CURLOPT_RETURNTRANSFER => true,
]);
$body = curl_exec($call);
if ($body === false) {
    http_response_code(500);
    echo curl_error($call);
    return;
}
http_response_code(curl_getinfo($call, CURLINFO_RESPONSE_CODE));
header('Content-Type: application/json');
echo $body;
