const http = require('node:http')
const nodemailer = require('nodemailer')
const { Pool } = require('pg')

const db = new Pool({ connectionString: process.env.DATABASE_URL })
const mail = nodemailer.createTransport(process.env.SMTP_URL)

async function runJobs() {
  await db.query(`select id from jobs where due < ${Date.now()} order by id`)
  setTimeout(runJobs, 150)
}

async function products() {
  const { rows } = await db.query('select * from products order by id')
  for (const product of rows) {
    const orders = await db.query({
      name: 'orders-of-product',
      text: 'select count(*)::int as n from orders where product_id = $1',
      values: [product.id],
    })
    product.orders = orders.rows[0].n
    await db.query('select max(id) from orders where product_id = $1', [product.id])
  }
  return rows
}

async function placeOrder(req) {
  let text = ''
  for await (const chunk of req) text += chunk
  const { rows } = await db.query('insert into orders (product_id) values ($1) returning id', [JSON.parse(text).product_id])
  await fetch('https://api.payments.test/v1/charges', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ order: rows[0].id, amount: 19.99 }),
  })
  for (let attempt = 0; attempt < 2; attempt++) {
    await mail.sendMail({
      from: 'shop@example.test',
      to: 'ana@example.test',
      subject: `Order ${rows[0].id} confirmed`,
      text: 'Thank you for your order.',
      html: '<p>Thank you for your order.</p>',
    })
  }
  setTimeout(() => db.query("insert into audit (note) values ('order placed')"), 100)
  return rows[0]
}

const routes = {
  'GET /health': async () => (await db.query('select 1 as ok')).rows[0],
  'GET /products': products,
  'POST /orders': placeOrder,
  'GET /orders': async () => (await db.query('select count(*)::int as orders from orders')).rows[0],
  'GET /settings': async () => (await db.query('show statement_timeout')).rows[0],
}

http.createServer(async (req, res) => {
  const body = await routes[`${req.method} ${req.url}`](req)
  res.writeHead(200, { 'Content-Type': 'application/json' })
  res.end(JSON.stringify(body))
}).listen(8080)

runJobs()
