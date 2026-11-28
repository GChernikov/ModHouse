-- The revenue per country for the period of an invoice run.
SELECT country, sum(revenue) AS revenue
FROM reports__daily_revenue
WHERE day >= {from:Date} AND day <= {to:Date}
GROUP BY country
ORDER BY revenue DESC
