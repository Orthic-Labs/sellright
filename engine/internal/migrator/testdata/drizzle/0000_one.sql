CREATE TABLE a (id int PRIMARY KEY);
--> statement-breakpoint
CREATE TABLE b (id int);
CREATE INDEX b_id ON b (id);
