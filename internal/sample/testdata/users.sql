-- Seeds the sample's MySQL database with the users in users.json, which the
-- server reads from its secure-file-priv directory.
CREATE TABLE users (
  position INT PRIMARY KEY,
  id VARCHAR(64) NOT NULL UNIQUE,
  data JSON NOT NULL
);

INSERT INTO users (position, id, data)
SELECT position, id, data
FROM JSON_TABLE(
  CONVERT(LOAD_FILE('/var/lib/mysql-files/users.json') USING utf8mb4),
  '$.users[*]' COLUMNS (position FOR ORDINALITY, id VARCHAR(64) PATH '$.id', data JSON PATH '$')
) AS seeded;
