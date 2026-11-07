CREATE OR REPLACE VIEW report_v_revenue_by_period ON CLUSTER '{cluster}'
AS SELECT
    country,
    sum(revenue) AS revenue
FROM report_daily_revenue
WHERE (day >= {from:Date}) AND (day <= {to:Date})
GROUP BY country;
