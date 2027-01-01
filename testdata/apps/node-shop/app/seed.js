const { Client } = require('pg')
const { randomInt, randomUUID } = require('node:crypto')

async function main() {
  const db = new Client({ connectionString: process.env.DATABASE_URL })
  await db.connect()
  for (let i = 0; i < 5; i++) {
    await db.query('insert into products (name, price) values ($1, $2)', [randomUUID(), randomInt(100, 10_000)])
  }
  await db.end()
}

main()
