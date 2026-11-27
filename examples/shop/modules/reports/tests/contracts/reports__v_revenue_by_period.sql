-- A parameterised view: DESCRIBE needs parameter values, so the contract describes this query.
SELECT * FROM reports__v_revenue_by_period(from = '2026-01-01', to = '2026-01-31')
