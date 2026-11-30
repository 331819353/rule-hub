-- Run in FREEPDB1 with CURRENT_SCHEMA set to the schema that owns the result tables.
-- Synthetic sales, 2026-09-01 through 2026-11-28, no customer records.
WHENEVER SQLERROR EXIT SQL.SQLCODE

CREATE TABLE op_sales_detail_wide AS
WITH dates AS (
    SELECT DATE '2026-09-01' + LEVEL - 1 AS stat_date, LEVEL AS day_no
    FROM dual CONNECT BY LEVEL <= DATE '2026-11-28' - DATE '2026-09-01' + 1
), organizations (organization_id, region_name, org_no) AS (
    SELECT 'EAST', '华东', 1 FROM dual UNION ALL
    SELECT 'SOUTH', '华南', 2 FROM dual UNION ALL
    SELECT 'NORTH', '华北', 3 FROM dual UNION ALL
    SELECT 'WEST', '西部', 4 FROM dual
), channels (channel_code, channel_name, channel_no) AS (
    SELECT 'ONLINE', '线上商城', 1 FROM dual UNION ALL
    SELECT 'RETAIL', '直营门店', 2 FROM dual UNION ALL
    SELECT 'PARTNER', '合作渠道', 3 FROM dual
), categories (category_code, category_name, category_no, unit_price) AS (
    SELECT 'HOME', '家居', 1, 328 FROM dual UNION ALL
    SELECT 'CARE', '日用护理', 2, 138 FROM dual UNION ALL
    SELECT 'DIGITAL', '数码', 3, 688 FROM dual UNION ALL
    SELECT 'OUTDOOR', '户外', 4, 418 FROM dual
), demand AS (
    SELECT d.stat_date, o.organization_id, o.region_name, c.channel_code, c.channel_name,
           p.category_code, p.category_name, p.unit_price,
           13 + MOD(d.day_no * 13 + o.org_no * 11 + c.channel_no * 7 + p.category_no * 17, 66) AS order_count,
           3 + MOD(d.day_no + o.org_no + p.category_no * 3, 10) AS return_pct,
           50 + MOD(d.day_no + o.org_no * 4 + c.channel_no, 16) AS cost_pct,
           31 + o.org_no * 5 + c.channel_no * 3 + p.category_no * 2 AS budget_orders
    FROM dates d CROSS JOIN organizations o CROSS JOIN channels c CROSS JOIN categories p
), amounts AS (
    SELECT stat_date, organization_id, region_name, channel_code, channel_name, category_code, category_name,
           order_count, order_count * unit_price AS gross_sales,
           ROUND(order_count * unit_price * return_pct / 100, 2) AS return_amount,
           ROUND(order_count * unit_price * (100 - return_pct) / 100, 2) AS net_revenue,
           ROUND(order_count * unit_price * cost_pct / 100, 2) AS product_cost,
           order_count * 12 AS fulfillment_cost, budget_orders * unit_price AS budget_revenue
    FROM demand
)
SELECT stat_date, organization_id, region_name, channel_code, channel_name, category_code, category_name,
       CAST(order_count AS NUMBER(9,0)) AS order_count,
       CAST(gross_sales AS NUMBER(16,2)) AS gross_sales,
       CAST(return_amount AS NUMBER(16,2)) AS return_amount,
       CAST(net_revenue AS NUMBER(16,2)) AS net_revenue,
       CAST(product_cost AS NUMBER(16,2)) AS product_cost,
       CAST(fulfillment_cost AS NUMBER(16,2)) AS fulfillment_cost,
       CAST(net_revenue - product_cost - fulfillment_cost AS NUMBER(16,2)) AS gross_profit,
       CAST(budget_revenue AS NUMBER(16,2)) AS budget_revenue,
       CAST(net_revenue - budget_revenue AS NUMBER(16,2)) AS budget_gap,
       CAST(ROUND(100 * (net_revenue - product_cost - fulfillment_cost) / NULLIF(net_revenue, 0), 2) AS NUMBER(8,2)) AS gross_margin_pct,
       CAST(ROUND(100 * net_revenue / NULLIF(budget_revenue, 0), 2) AS NUMBER(8,2)) AS attainment_pct,
       CASE WHEN net_revenue >= budget_revenue THEN '达标'
            WHEN net_revenue >= 0.8 * budget_revenue THEN '接近预算' ELSE '低于预算' END AS performance_band
FROM amounts;

ALTER TABLE op_sales_detail_wide ADD CONSTRAINT op_sales_detail_pk
    PRIMARY KEY (stat_date, organization_id, channel_code, category_code);

CREATE TABLE op_daily_kpi_wide AS
SELECT stat_date, organization_id, region_name, channel_code, channel_name,
       CAST(SUM(order_count) AS NUMBER(12,0)) AS order_count,
       CAST(SUM(net_revenue) AS NUMBER(16,2)) AS net_revenue,
       CAST(SUM(return_amount) AS NUMBER(16,2)) AS return_amount,
       CAST(SUM(product_cost + fulfillment_cost) AS NUMBER(16,2)) AS total_cost,
       CAST(SUM(gross_profit) AS NUMBER(16,2)) AS gross_profit,
       CAST(SUM(budget_revenue) AS NUMBER(16,2)) AS budget_revenue,
       CAST(SUM(budget_gap) AS NUMBER(16,2)) AS budget_gap,
       CAST(ROUND(100 * SUM(gross_profit) / NULLIF(SUM(net_revenue), 0), 2) AS NUMBER(8,2)) AS gross_margin_pct,
       CAST(ROUND(100 * SUM(net_revenue) / NULLIF(SUM(budget_revenue), 0), 2) AS NUMBER(8,2)) AS attainment_pct
FROM op_sales_detail_wide
GROUP BY stat_date, organization_id, region_name, channel_code, channel_name;

ALTER TABLE op_daily_kpi_wide ADD CONSTRAINT op_daily_kpi_pk
    PRIMARY KEY (stat_date, organization_id, channel_code);

CREATE TABLE op_monthly_target_wide AS
SELECT TRUNC(stat_date, 'MM') AS stat_month, organization_id, region_name, channel_code, channel_name,
       MAX(stat_date) AS data_through_date,
       CAST(COUNT(*) AS NUMBER(3,0)) AS covered_days,
       CAST(SUM(order_count) AS NUMBER(12,0)) AS order_count,
       CAST(SUM(net_revenue) AS NUMBER(16,2)) AS net_revenue,
       CAST(SUM(total_cost) AS NUMBER(16,2)) AS total_cost,
       CAST(SUM(gross_profit) AS NUMBER(16,2)) AS gross_profit,
       CAST(SUM(budget_revenue) AS NUMBER(16,2)) AS budget_revenue,
       CAST(SUM(budget_gap) AS NUMBER(16,2)) AS budget_gap,
       CAST(ROUND(100 * SUM(gross_profit) / NULLIF(SUM(net_revenue), 0), 2) AS NUMBER(8,2)) AS gross_margin_pct,
       CAST(ROUND(100 * SUM(net_revenue) / NULLIF(SUM(budget_revenue), 0), 2) AS NUMBER(8,2)) AS attainment_pct,
       CASE WHEN SUM(net_revenue) >= SUM(budget_revenue) THEN '达标'
            WHEN SUM(net_revenue) >= 0.8 * SUM(budget_revenue) THEN '接近预算' ELSE '低于预算' END AS performance_band
FROM op_daily_kpi_wide
GROUP BY TRUNC(stat_date, 'MM'), organization_id, region_name, channel_code, channel_name;

ALTER TABLE op_monthly_target_wide ADD CONSTRAINT op_monthly_target_pk
    PRIMARY KEY (stat_month, organization_id, channel_code);
