-- Create "torrent_clients" table
CREATE TABLE `torrent_clients` (`id` text NOT NULL, `url` text NOT NULL, `mode` text NOT NULL, `username` text NOT NULL DEFAULT (''), `secret` text NOT NULL DEFAULT (''), PRIMARY KEY (`id`));
