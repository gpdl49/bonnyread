-- Create "login_throttles" table
CREATE TABLE `login_throttles` (`id` text NOT NULL, `failures` integer NOT NULL DEFAULT (0), `window_start` datetime NOT NULL, `blocked_until` datetime NULL, PRIMARY KEY (`id`));
-- Create index "loginthrottle_window_start" to table: "login_throttles"
CREATE INDEX `loginthrottle_window_start` ON `login_throttles` (`window_start`);
