-- SummingMergeTree collapses rows on merges only: aggregate when reading.
SELECT day, country, sum(revenue) AS revenue, sum(orders) AS orders
FROM report_daily_revenue
GROUP BY day, country
ORDER BY day, country
