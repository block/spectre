-- Creates and seeds the weather service's database.
CREATE TABLE users (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  name VARCHAR(100) NOT NULL
);

CREATE TABLE saved_locations (
  id BIGINT PRIMARY KEY AUTO_INCREMENT,
  user_id BIGINT NOT NULL,
  label VARCHAR(100) NOT NULL,
  location VARCHAR(64) NOT NULL,
  created_at DATETIME NOT NULL DEFAULT CURRENT_TIMESTAMP,
  FOREIGN KEY (user_id) REFERENCES users (id)
);

INSERT INTO users (id, name) VALUES
  (1, 'Ada Lovelace'),
  (2, 'Grace Hopper'),
  (3, 'Alan Turing');

INSERT INTO saved_locations (user_id, label, location, created_at) VALUES
  (1, 'Home', 'london', '2026-09-01 08:30:00'),
  (1, 'Conference', 'sydney', '2026-09-14 19:05:12'),
  (2, 'Office', 'sydney', '2026-08-22 12:00:00');
