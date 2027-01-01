const http = require('node:http')
const { Pool } = require('pg')

const db = new Pool({ connectionString: process.env.DATABASE_URL })

async function products() {
  const { rows } = await db.query('select * from products order by id')
  for (const product of rows) {
    const orders = await db.query({
      name: 'orders-of-product',
      text: 'select count(*)::int as n from orders where product_id = $1',
      values: [product.id],
    })
    product.orders = orders.rows[0].n
  }
  return rows
}

async function placeOrder(req) {
  let text = ''
  for await (const chunk of req) text += chunk
  const { rows } = await db.query('insert into orders (product_id) values ($1) returning id', [JSON.parse(text).product_id])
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
