// Command shop drives a small web shop against PostgreSQL, with a random mix of
// traffic chosen by the seed. It exists to test stale-reads, not to be realistic.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const schema = `
create table if not exists users(id bigserial primary key, email text unique, name text, visits int not null default 0);
create table if not exists products(id bigserial primary key, category int, title text, price int, stock int);
create index if not exists products_category on products(category);
create table if not exists carts(user_id bigint references users on delete cascade, product_id bigint references products, qty int, primary key(user_id, product_id));
create table if not exists orders(id bigserial primary key, user_id bigint references users on delete cascade, total int, status text, created timestamptz default now());
create index if not exists orders_user on orders(user_id);
create table if not exists order_items(order_id bigint references orders on delete cascade, product_id bigint, qty int);
create index if not exists order_items_order on order_items(order_id);
create or replace view recent_orders as select o.id, o.user_id, o.total, o.status, u.name from orders o join users u on u.id=o.user_id;
`

func main() {
	dsn := flag.String("db", "", "connection string (the proxy)")
	setup := flag.Bool("setup", false, "create and fill the tables, then exit")
	users := flag.Int("users", 200, "users")
	workers := flag.Int("workers", 16, "concurrent users")
	length := flag.Duration("for", 20*time.Second, "how long to run")
	seed := flag.Uint64("seed", 1, "random seed; also picks the traffic mix")
	burst := flag.Bool("burst", false, "rewrite 200,000 rows every few seconds, to make real lag")
	flag.Parse()
	ctx := context.Background()
	cfg, err := pgxpool.ParseConfig(*dsn)
	if err != nil {
		log.Fatal(err)
	}
	cfg.MaxConns = int32(*workers) + 2
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()
	exec := func(sql string, args ...any) {
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			log.Fatalf("%s: %v", sql, err)
		}
	}
	if *setup {
		if _, err := pool.Exec(ctx, schema, pgx.QueryExecModeSimpleProtocol); err != nil {
			log.Fatal(err)
		}
		exec("insert into users(email,name) select 'u'||i||'@example.com', 'user '||i from generate_series(1,$1::int) i on conflict do nothing", *users)
		exec("insert into products(category,title,price,stock) select i%50, 'product '||i, 100+i%900, 100000 from generate_series(1,5000) i")
		exec("insert into orders(user_id,total,status) select 1+i%$1::int, i%500, 'paid' from generate_series(1,20000) i", *users)
		exec("create table if not exists filler(id int primary key, v text)")
		exec("insert into filler select i, repeat('x',200) from generate_series(1,200000) i on conflict do nothing")
		return
	}
	mix := rand.New(rand.NewPCG(*seed, 99))
	var weight [9]float64
	total := 0.0
	for i := range weight {
		weight[i] = 0.1 + mix.Float64()
		total += weight[i]
	}
	think := time.Duration(1+mix.IntN(30)) * time.Millisecond
	end := time.Now().Add(*length)
	var ops atomic.Int64
	var wg sync.WaitGroup
	if *burst {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for time.Now().Before(end) {
				exec("update filler set v = repeat(chr(97+(random()*20)::int),200)")
				time.Sleep(3 * time.Second)
			}
		}()
	}
	for w := 0; w < *workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(*seed, uint64(w)))
			for time.Now().Before(end) {
				u := 1 + rng.IntN(*users)
				for i := 0; i < 3+rng.IntN(8) && time.Now().Before(end); i++ {
					x := rng.Float64() * total
					op := 0
					for ; op < len(weight)-1 && x > weight[op]; op++ {
						x -= weight[op]
					}
					if err := act(ctx, pool, rng, op, u); err != nil {
						log.Printf("op %d: %v", op, err)
					}
					ops.Add(1)
					time.Sleep(time.Duration(rng.Float64() * 2 * float64(think)))
				}
			}
		}()
	}
	wg.Wait()
	fmt.Printf("%d operations, think time %s\n", ops.Load(), think)
}

func act(ctx context.Context, db *pgxpool.Pool, rng *rand.Rand, op, u int) error {
	drain := func(sql string, args ...any) error {
		rows, err := db.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
		}
		return rows.Err()
	}
	p := 1 + rng.IntN(5000)
	switch op {
	case 0: // profile page
		if _, err := db.Exec(ctx, "update users set visits = visits + 1 where id = $1", u); err != nil {
			return err
		}
		return drain("select id, name, email from users where id = $1", u) // does not show visits
	case 1:
		if _, err := db.Exec(ctx, "insert into carts(user_id, product_id, qty) values ($1, $2, 1) on conflict (user_id, product_id) do update set qty = carts.qty + 1", u, p); err != nil {
			return err
		}
		return drain("select c.product_id, c.qty, p.title, p.price from carts c join products p on p.id = c.product_id where c.user_id = $1", u)
	case 2:
		return drain("select id, title, price from products where category = $1 order by id limit 20", rng.IntN(50))
	case 3:
		return drain("select * from products where id = $1", p)
	case 4: // checkout
		tx, err := db.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		var id int64
		if err := tx.QueryRow(ctx, "insert into orders(user_id, total, status) values ($1, $2, 'new') returning id", u, rng.IntN(500)).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "insert into order_items(order_id, product_id, qty) select $1, product_id, qty from carts where user_id = $2", id, u); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "delete from carts where user_id = $1", u); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, "update products set stock = stock - 1 where id = $1", p); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return drain("select id, user_id, total, status from orders where id = $1 and user_id = $2", id, u)
	case 5:
		return drain("select id, total, status from orders where user_id = $1 order by id desc limit 10", u)
	case 6:
		_, err := db.Exec(ctx, "update users set name = $2 where id = $1", u, fmt.Sprintf("user %d", rng.IntN(1e6)))
		if err != nil {
			return err
		}
		return drain("select * from recent_orders where user_id = $1 order by id desc limit 5", u)
	case 7:
		return drain("select count(*) from orders where status = 'new'")
	default:
		_, err := db.Exec(ctx, "update products set price = $2 where id = $1", p, rng.IntN(900))
		return err
	}
}
