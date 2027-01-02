CREATE TABLE current_distribution
(
    key             TEXT NOT NULL PRIMARY KEY,
    value_size      INT  NOT NULL,
    version         INT,
    expires_at_size INT  NOT NULL,
    vectors         TEXT,
    location        INT  NOT NULL
) WITHOUT ROWID;

CREATE TABLE future_distribution
(
    key          TEXT NOT NULL PRIMARY KEY,
    old_location INT  NOT NULL,
    new_location INT  NOT NULL
) WITHOUT ROWID;
