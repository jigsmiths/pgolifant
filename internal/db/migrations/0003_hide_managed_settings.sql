UPDATE queries SET is_catalog = 1
WHERE rtrim(lower(sql_text), ';') IN ('set statement_timeout = ?', 'set default_transaction_read_only = on');
