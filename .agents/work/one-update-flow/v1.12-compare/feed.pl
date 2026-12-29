# Serves the static feeds on 127.0.0.1. Every path under /down/ answers 500.
use strict; use warnings; use IO::Socket::INET;
my ($root, $port) = @ARGV;
$SIG{CHLD} = 'IGNORE';
my $s = IO::Socket::INET->new(LocalAddr => '127.0.0.1', LocalPort => $port, Listen => 128, ReuseAddr => 1) or die "listen: $!";
while (1) {
  my $c = $s->accept or next;
  if (fork) { close $c; next }
  my $line = <$c> // '';
  while (defined(my $h = <$c>)) { last if $h =~ /^\r?\n$/ }
  my ($path) = $line =~ m{^\w+ ([^ ?]+)};
  $path = lc($path // '/');
  my ($code, $body) = ('404 Not Found', '{}');
  if ($path =~ m{^/down/}) { $code = '500 Internal Server Error' }
  elsif ($path !~ /\.\./ && open(my $f, '<:raw', "$root$path") && -f "$root$path") { local $/; $body = <$f>; $code = '200 OK' }
  my $type = $path =~ /\.nupkg$/ ? 'application/octet-stream' : 'application/json';
  binmode $c;
  print $c "HTTP/1.1 $code\r\nContent-Type: $type\r\nContent-Length: " . length($body) . "\r\nConnection: close\r\n\r\n" . ($line =~ /^HEAD/ ? '' : $body);
  close $c; exit 0;
}
