-- 只在已配置的共享实例及项目 Schema 中装载本机样例。业务表与授权均不由应用启动过程创建。
\set ON_ERROR_STOP on
BEGIN;
SET LOCAL search_path TO rulehub, public;
DO $$
BEGIN
    IF current_database() <> 'mock_data' OR current_user <> 'mock_app'
        OR current_setting('server_version_num')::int / 10000 <> 17
        OR current_schema() IS DISTINCT FROM 'rulehub'
        OR to_regclass('rulehub.rulehub_local_settings') IS NULL
        OR NOT EXISTS (SELECT FROM pg_extension WHERE extname = 'vector' AND extnamespace = 'public'::regnamespace)
    THEN RAISE EXCEPTION 'Expected shared PostgreSQL 17 and the existing Rule Hub schema';
    END IF;
END $$;

-- 门店编码是四种响应间的关联键。复跑只补缺失编码，不覆盖本机已有记录。
CREATE TABLE IF NOT EXISTS rulehub.rulehub_http_demo_stores (
    store_id text PRIMARY KEY,
    store_name text NOT NULL,
    region text NOT NULL,
    city text NOT NULL,
    opened_on date NOT NULL
);
INSERT INTO rulehub.rulehub_http_demo_stores (store_id, store_name, region, city, opened_on) VALUES
    ('S01', '滨江店', '华东', '杭州', '2023-05-16'),
    ('S02', '金桥店', '华东', '上海', '2024-03-09'),
    ('S03', '天河店', '华南', '广州', '2022-09-18'),
    ('S04', '南山店', '华南', '深圳', '2023-11-11'),
    ('S05', '朝阳店', '华北', '北京', '2024-08-02'),
    ('S06', '和平店', '华北', '天津', '2025-02-23')
ON CONFLICT (store_id) DO NOTHING;

-- 以稳定编号形成两个月的订单明细。单价为定点数，每行是一笔单品订单，汇总与排行只统计已完成订单。
CREATE TABLE IF NOT EXISTS rulehub.rulehub_http_demo_orders (
    order_id integer PRIMARY KEY,
    ordered_on date NOT NULL,
    store_id text NOT NULL REFERENCES rulehub.rulehub_http_demo_stores(store_id),
    product text NOT NULL,
    category text NOT NULL,
    quantity integer NOT NULL CHECK (quantity > 0),
    unit_price numeric(12,2) NOT NULL CHECK (unit_price > 0),
    status text NOT NULL CHECK (status IN ('已完成', '已退货', '待发货'))
);
WITH products(code, product, category, price) AS (VALUES
    (0, '双门冰箱', '冰箱', 2499.00), (1, '对开门冰箱', '冰箱', 4299.50),
    (2, '滚筒洗衣机', '洗衣机', 1899.00), (3, '洗烘一体机', '洗衣机', 3199.90),
    (4, '变频挂机', '空调', 2299.00), (5, '节能柜机', '空调', 4899.00)
)
INSERT INTO rulehub.rulehub_http_demo_orders
    (order_id, ordered_on, store_id, product, category, quantity, unit_price, status)
SELECT 1001 + i, date '2026-10-01' + i * 61 / 72, 'S0' || (i % 6 + 1),
       p.product, p.category, 1 + (i / 4 + i) % 3, p.price,
       CASE WHEN i % 11 = 0 THEN '已退货' WHEN i >= 68 THEN '待发货' ELSE '已完成' END
FROM generate_series(0, 71) AS g(i)
JOIN products p ON p.code = (i + i / 6) % 6
ON CONFLICT (order_id) DO NOTHING;

-- 以实际写入结果检查门店关联和已完成金额，供调用方与 HTTP 汇总交叉核对。
SELECT count(DISTINCT store_id) AS stores, count(*) AS orders,
       count(*) FILTER (WHERE status = '已完成') AS completed,
       sum(quantity * unit_price) FILTER (WHERE status = '已完成') AS sales
FROM rulehub.rulehub_http_demo_orders;
COMMIT;
