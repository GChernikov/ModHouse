CREATE TABLE IF NOT EXISTS orders_queue ON CLUSTER c (id UInt64) ENGINE = RabbitMQ SETTINGS rabbitmq_host_port = 'rabbit:5672', rabbitmq_exchange_name = 'orders', rabbitmq_format = 'JSONEachRow'
