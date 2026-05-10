FROM busybox:1.36

WORKDIR /data
EXPOSE 2560 10080

CMD ["sh", "-c", "httpd -f -p 10080 -h /data"]