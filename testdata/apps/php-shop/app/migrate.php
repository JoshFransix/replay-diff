<?php

$db = new PDO(getenv('DATABASE_DSN'));
$db->exec('create table if not exists customers (id serial primary key, name text not null, email text not null)');
$db->exec('create table if not exists orders (id serial primary key, customer_id int not null references customers, amount int not null)');
