CREATE OR REPLACE VIEW reports__v_revenue_by_period ON CLUSTER '{cluster}'
AS SELECT
    country,
    sum(revenue) AS revenue
FROM reports__daily_revenue
WHERE (day >= {from:Date}) AND (day <= {to:Date})
GROUP BY country;
