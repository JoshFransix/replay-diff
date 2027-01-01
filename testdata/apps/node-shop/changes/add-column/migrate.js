const { Client } = require('pg')

async function main() {
  const db = new Client({ connectionString: process.env.DATABASE_URL, ssl: true })
  await db.connect()
  await db.query(`
    create table if not exists products (id serial primary key, name text not null, price int not null);
    create table if not exists orders (id serial primary key, product_id int not null references products);
    create table if not exists jobs (id serial primary key, due bigint not null);
    create table if not exists audit (id serial primary key, note text not null);
    alter table products add column if not exists sku text not null default 'none';
    alter database app set statement_timeout = '7s';
  `)
  await db.end()
}

main()
