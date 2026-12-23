CREATE TABLE current_distribution
(
    key      TEXT NOT NULL PRIMARY KEY,
    size     INT  NOT NULL,
    location INT  NOT NULL
);

CREATE TABLE future_distribution
(
    key          TEXT NOT NULL PRIMARY KEY,
    size         INT  NOT NULL,
    old_location INT  NOT NULL,
    new_location INT  NOT NULL
);