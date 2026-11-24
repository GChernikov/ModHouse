-- The view looks the country up at insert time: customers and the dictionary are
-- ready before the orders arrive.
SYSTEM RELOAD DICTIONARY dict_customers
